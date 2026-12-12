// Package helpdesk is help desk and ticketing for Laravel for Go: tickets with departments,
// categories, comments (replies, internal notes, system comments), attachments, watchers, an
// audit history, status rules and SLA policies (business hours, pauses, breach checks). Every
// change dispatches an event (see events.go).
package helpdesk

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/middleware"
	"go.laravel.com/rate"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

// Actor is who acts: a user type label and its id (any key type), plus optional display fields
// copied into metadata, so the ticket still names them after a rename or delete.
type Actor struct {
	Kind  string
	ID    string
	Name  string
	Email string
}

// NewActor returns an actor of kind with id (any key type).
func NewActor(kind string, id any) Actor { return Actor{Kind: kind, ID: fmt.Sprint(id)} }

// Named returns a copy with display fields.
func (a Actor) Named(name, email string) Actor {
	a.Name, a.Email = name, email
	return a
}

// Snapshot is {"name", "email"} with only the fields that are set.
func (a Actor) Snapshot() map[string]any {
	s := map[string]any{}
	if a.Name != "" {
		s["name"] = a.Name
	}
	if a.Email != "" {
		s["email"] = a.Email
	}
	return s
}

// TicketStatus is where a ticket is in its life.
type TicketStatus string

// Statuses.
const (
	Open       TicketStatus = "open"
	Pending    TicketStatus = "pending"
	InProgress TicketStatus = "in_progress"
	OnHold     TicketStatus = "on_hold"
	Resolved   TicketStatus = "resolved"
	Closed     TicketStatus = "closed"
)

// Statuses lists every status.
var Statuses = []TicketStatus{Open, Pending, InProgress, OnHold, Resolved, Closed}

// AllowedTransitions are the statuses s may move to. Closed goes back to Open only when reopening
// is allowed.
func (s TicketStatus) AllowedTransitions(allowReopen bool) []TicketStatus {
	switch s {
	case Open:
		return []TicketStatus{Pending, InProgress, OnHold, Resolved, Closed}
	case Pending:
		return []TicketStatus{Open, InProgress, OnHold, Resolved, Closed}
	case InProgress:
		return []TicketStatus{Pending, OnHold, Resolved, Closed}
	case OnHold:
		return []TicketStatus{Open, Pending, InProgress, Resolved, Closed}
	case Resolved:
		return []TicketStatus{Open, Closed}
	case Closed:
		if allowReopen {
			return []TicketStatus{Open}
		}
	}
	return nil
}

// CanTransitionTo reports whether s may move to to.
func (s TicketStatus) CanTransitionTo(to TicketStatus, allowReopen bool) bool {
	return slices.Contains(s.AllowedTransitions(allowReopen), to)
}

// IsOpen: Resolved and Closed are done; everything else is still being worked.
func (s TicketStatus) IsOpen() bool { return s != Resolved && s != Closed }

// PausesSLA: Pending and OnHold stop the resolution SLA clock.
func (s TicketStatus) PausesSLA() bool { return s == Pending || s == OnHold }

// ParseStatus checks a status value.
func ParseStatus(value string) (TicketStatus, error) {
	if s := TicketStatus(value); slices.Contains(Statuses, s) {
		return s, nil
	}
	return "", invalid("Unknown TicketStatus `%s`.", value)
}

// TicketPriority is how urgent a ticket is.
type TicketPriority string

// Priorities.
const (
	Low    TicketPriority = "low"
	Medium TicketPriority = "medium"
	High   TicketPriority = "high"
	Urgent TicketPriority = "urgent"
)

// Priorities lists every priority, lowest first.
var Priorities = []TicketPriority{Low, Medium, High, Urgent}

// Weight is 1 (low) to 4 (urgent), for sorting.
func (p TicketPriority) Weight() int { return slices.Index(Priorities, p) + 1 }

// CommentType: Note is internal (operators only); System has no author.
type CommentType string

// Comment types.
const (
	Reply  CommentType = "reply"
	Note   CommentType = "note"
	System CommentType = "system"
)

// HistoryAction is what a history entry records.
type HistoryAction string

// History actions.
const (
	ActionCreated           HistoryAction = "created"
	ActionStatusChanged     HistoryAction = "status_changed"
	ActionPriorityChanged   HistoryAction = "priority_changed"
	ActionAssigned          HistoryAction = "assigned"
	ActionUnassigned        HistoryAction = "unassigned"
	ActionCommentAdded      HistoryAction = "comment_added"
	ActionAttachmentAdded   HistoryAction = "attachment_added"
	ActionAttachmentRemoved HistoryAction = "attachment_removed"
	ActionClosed            HistoryAction = "closed"
	ActionReopened          HistoryAction = "reopened"
)

func invalid(format string, args ...any) error {
	return &web.Error{Status: http.StatusUnprocessableEntity, Message: fmt.Sprintf(format, args...)}
}

// Config holds the package settings.
type Config struct {
	// ReferencePrefix: reference numbers are <prefix>-00042. Default HD.
	ReferencePrefix string
	DefaultStatus   TicketStatus
	DefaultPriority TicketPriority
	// AllowReopen is HELPDESK_ALLOW_REOPEN, default true: closed tickets may go back to open.
	AllowReopen bool
	// AutoCloseDays is HELPDESK_AUTO_CLOSE_DAYS: help-desk:close-stale closes resolved tickets
	// idle this long (0 = not configured).
	AutoCloseDays int
	// AppKey and AppName (HELPDESK_APP_KEY / HELPDESK_APP_NAME) are stamped on tickets when
	// several apps share the tables.
	AppKey, AppName string
	// AttachmentDisk is HELPDESK_ATTACHMENT_DISK, default local.
	AttachmentDisk    string
	AttachmentPath    string
	AllowedExtensions []string
	MaxFileSizeKB     int

	// CannedVariables resolves extra {name} placeholders of canned responses.
	CannedVariables map[string]CannedVariable

	// ResolveRequester finds who sent an inbound email. nil, or a nil Actor, fails the email
	// ("No user found").
	ResolveRequester func(ctx context.Context, email, name string) (*Actor, error)
	// WebhookPrefix is where the inbound routes live (POST <prefix>/mailgun|sendgrid|resend|
	// postmark), default help-desk/webhooks; "" = no routes. Each fails closed (403) until its
	// secret is set.
	WebhookPrefix string
	// WebhookRateLimit is requests per minute per client on the webhook and API routes, default 60 (0 = off).
	WebhookRateLimit int
	// MailgunSigningKey is HELPDESK_MAILGUN_SIGNING_KEY.
	MailgunSigningKey string
	// SendGridWebhookUsername/Password are HELPDESK_SENDGRID_WEBHOOK_USERNAME/PASSWORD (basic auth).
	SendGridWebhookUsername, SendGridWebhookPassword string
	// PostmarkWebhookUsername/Password are HELPDESK_POSTMARK_WEBHOOK_USERNAME/PASSWORD (basic auth).
	PostmarkWebhookUsername, PostmarkWebhookPassword string
	// ResendWebhookSecret is HELPDESK_RESEND_WEBHOOK_SECRET (Svix, whsec_...).
	ResendWebhookSecret string
	// ResendAPIKey is HELPDESK_RESEND_API_KEY (or RESEND_API_KEY): fetches the body Resend's
	// webhook leaves out.
	ResendAPIKey string
	// StoreRawPayload is HELPDESK_STORE_RAW_PAYLOAD: keep the webhook body on the email.
	StoreRawPayload bool
	// InboundRetentionDays is how long help-desk:clean-emails keeps processed emails, default 30.
	InboundRetentionDays int

	// APIClients are the satellite apps allowed on the signed ticket API, by app key. None = no
	// API routes.
	APIClients map[string]APIClient
	// APIPrefix is where the API routes live, default help-desk/api.
	APIPrefix string
	// APITolerance is HELPDESK_API_TOLERANCE: how far a request's timestamp may drift, default 5
	// minutes. Each nonce is accepted once.
	APITolerance time.Duration
	// MaxInlineAttachmentKB is HELPDESK_API_MAX_INLINE_ATTACHMENT: the cap of a base64 attachment
	// sent over the API, default 2048.
	MaxInlineAttachmentKB int

	// APIURL, APISecret and APITimeout (HELPDESK_API_URL, HELPDESK_API_SECRET, HELPDESK_API_TIMEOUT
	// in seconds, default 10) are the satellite side: see Remote. APIAppKey defaults to AppKey.
	APIURL, APIAppKey, APISecret string
	APITimeout                   time.Duration
}

// DefaultConfig is the config without env vars.
func DefaultConfig() Config {
	return Config{ReferencePrefix: "HD", DefaultStatus: Open, DefaultPriority: Medium, AllowReopen: true,
		AttachmentDisk: "local", AttachmentPath: "help-desk/attachments",
		AllowedExtensions: []string{"jpg", "jpeg", "png", "gif", "pdf", "doc", "docx", "xls", "xlsx", "csv", "txt", "zip"},
		MaxFileSizeKB:     10240, WebhookPrefix: "help-desk/webhooks", WebhookRateLimit: 60, InboundRetentionDays: 30,
		APIPrefix: "help-desk/api", APITolerance: 5 * time.Minute, MaxInlineAttachmentKB: 2048, APITimeout: 10 * time.Second}
}

// HelpDesk is the package.
type HelpDesk struct {
	configure []func(cfg *Config)
	config    Config
}

// New returns the package. configure runs after the env vars.
func New(configure ...func(cfg *Config)) *HelpDesk {
	cfg := DefaultConfig()
	for _, c := range configure {
		c(&cfg)
	}
	return &HelpDesk{configure: configure, config: cfg}
}

// Register reads HELPDESK_*, adds the migrations, the help-desk:* commands, the inbound email job
// and webhook routes. Schedule the commands in the app.
func (h *HelpDesk) Register(app *laravel.Registrar) error {
	env := app.Env()
	cfg := DefaultConfig()
	cfg.AllowReopen = env.Bool("HELPDESK_ALLOW_REOPEN", cfg.AllowReopen)
	cfg.AutoCloseDays = env.Int("HELPDESK_AUTO_CLOSE_DAYS", 0)
	cfg.AppKey = env.String("HELPDESK_APP_KEY", "")
	cfg.AppName = env.String("HELPDESK_APP_NAME", "")
	cfg.AttachmentDisk = env.String("HELPDESK_ATTACHMENT_DISK", cfg.AttachmentDisk)
	cfg.MailgunSigningKey = env.String("HELPDESK_MAILGUN_SIGNING_KEY", "")
	cfg.SendGridWebhookUsername = env.String("HELPDESK_SENDGRID_WEBHOOK_USERNAME", "")
	cfg.SendGridWebhookPassword = env.String("HELPDESK_SENDGRID_WEBHOOK_PASSWORD", "")
	cfg.PostmarkWebhookUsername = env.String("HELPDESK_POSTMARK_WEBHOOK_USERNAME", "")
	cfg.PostmarkWebhookPassword = env.String("HELPDESK_POSTMARK_WEBHOOK_PASSWORD", "")
	cfg.ResendWebhookSecret = env.String("HELPDESK_RESEND_WEBHOOK_SECRET", "")
	cfg.ResendAPIKey = env.String("HELPDESK_RESEND_API_KEY", env.String("RESEND_API_KEY", ""))
	cfg.StoreRawPayload = env.Bool("HELPDESK_STORE_RAW_PAYLOAD", false)
	cfg.APITolerance = time.Duration(env.Int("HELPDESK_API_TOLERANCE", 300)) * time.Second
	cfg.MaxInlineAttachmentKB = env.Int("HELPDESK_API_MAX_INLINE_ATTACHMENT", cfg.MaxInlineAttachmentKB)
	cfg.APIURL = env.String("HELPDESK_API_URL", "")
	cfg.APISecret = env.String("HELPDESK_API_SECRET", "")
	cfg.APITimeout = time.Duration(env.Int("HELPDESK_API_TIMEOUT", 10)) * time.Second
	for _, c := range h.configure {
		c(&cfg)
	}
	h.config = cfg
	app.Services(h)
	app.Migrations(append(slices.Clone(Migrations), EmailMigrations...)...)
	app.Commands(&CheckSLABreachesCommand{}, &CloseStaleCommand{}, &CleanEmailsCommand{})
	app.Jobs(ProcessInboundEmail{})
	var throttle []web.Middleware
	if cfg.WebhookRateLimit > 0 {
		throttle = append(throttle, middleware.Throttle{Limit: rate.PerMinute(cfg.WebhookRateLimit), Bucket: "help-desk"})
	}
	app.Bare(func(route *routing.Router, _ *config.Config) {
		if prefix := strings.Trim(cfg.WebhookPrefix, "/"); prefix != "" {
			for _, driver := range []string{"mailgun", "sendgrid", "resend", "postmark"} {
				route.Post("/"+prefix+"/"+driver, h.inbound(driver)).Name("help-desk.webhooks." + driver).Middleware(throttle...)
			}
		}
		if prefix := strings.Trim(cfg.APIPrefix, "/"); prefix != "" && len(cfg.APIClients) > 0 {
			h.apiRoutes(route.Prefix("/"+prefix), throttle)
		}
	})
	return nil
}

// From resolves the registered service.
func From(ctx context.Context) *HelpDesk { return laravel.ServicesOf[*HelpDesk](ctx) }

// Config returns the settings in use.
func (h *HelpDesk) Config() Config { return h.config }

func settings(ctx context.Context) Config { return From(ctx).config }
