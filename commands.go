package helpdesk

import (
	"context"
	"flag"

	"go.laravel.com/console"
	"go.laravel.com/db"
	"go.laravel.com/schema"
)

// CheckSLABreachesCommand is help-desk:check-sla-breaches [--dry-run].
type CheckSLABreachesCommand struct{ dryRun bool }

func (*CheckSLABreachesCommand) Name() string { return "help-desk:check-sla-breaches" }
func (*CheckSLABreachesCommand) Description() string {
	return "Flag open tickets whose SLA first-response or resolution due date has passed"
}
func (c *CheckSLABreachesCommand) Flags(flags *flag.FlagSet) {
	flags.BoolVar(&c.dryRun, "dry-run", false, "Show what would be flagged without flagging")
}
func (c *CheckSLABreachesCommand) Run(ctx context.Context, out *console.Console) error {
	breaches, err := CheckBreaches(ctx, c.dryRun)
	if err != nil {
		return err
	}
	verb := "Flagged"
	if c.dryRun {
		verb = "Would flag"
	}
	for _, t := range breaches.FirstResponse {
		out.Linef("  %s first-response breach: %s", verb, t.ReferenceNumber)
	}
	for _, t := range breaches.Resolution {
		out.Linef("  %s resolution breach: %s", verb, t.ReferenceNumber)
	}
	out.Infof("Checked SLA breaches: %d first-response, %d resolution.", len(breaches.FirstResponse), len(breaches.Resolution))
	return nil
}

// CloseStaleCommand is help-desk:close-stale [--days N] [--status resolved] [--dry-run].
type CloseStaleCommand struct {
	days   int
	status string
	dryRun bool
}

func (*CloseStaleCommand) Name() string        { return "help-desk:close-stale" }
func (*CloseStaleCommand) Description() string { return "Close tickets idle for a number of days" }
func (c *CloseStaleCommand) Flags(flags *flag.FlagSet) {
	flags.IntVar(&c.days, "days", 0, "Days of inactivity (default: HELPDESK_AUTO_CLOSE_DAYS)")
	flags.StringVar(&c.status, "status", string(Resolved), "Only tickets in this status")
	flags.BoolVar(&c.dryRun, "dry-run", false, "Show what would be closed without closing")
}
func (c *CloseStaleCommand) Run(ctx context.Context, out *console.Console) error {
	days := c.days
	if days <= 0 {
		days = settings(ctx).AutoCloseDays
	}
	if days <= 0 {
		out.Info("Auto-close is not configured. Set HELPDESK_AUTO_CLOSE_DAYS or use --days.")
		return nil
	}
	status, err := ParseStatus(c.status)
	if err != nil {
		return err
	}
	tickets, err := CloseStale(ctx, days, status, c.dryRun)
	if err != nil {
		return err
	}
	verb := "Closed"
	if c.dryRun {
		verb = "Would close"
	}
	for _, t := range tickets {
		out.Linef("  %s: %s - %s", verb, t.ReferenceNumber, t.Title)
	}
	out.Infof("%s %d stale ticket(s).", verb, len(tickets))
	return nil
}

// Migrations creates the help desk tables; Register adds them. Actors (requesters, operators,
// authors) are kind + id strings: any user model, any key type.
var Migrations = []db.Migration{{Name: "2026_12_07_100000_create_help_desk_tables", Run: func(ctx context.Context) error {
	tables := []struct {
		name  string
		build func(t *schema.Blueprint)
	}{
		{"help_desk_departments", func(t *schema.Blueprint) {
			t.ID()
			t.String("name").Unique()
			t.String("slug").Unique()
			t.Text("description").Nullable()
			t.String("email").Nullable()
			t.Boolean("is_active").Default(true)
			t.Integer("sort_order").Default(0)
			t.Timestamps()
		}},
		{"help_desk_department_operator", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("department_id").References("help_desk_departments").CascadeOnDelete()
			t.String("operator_type")
			t.String("operator_id")
			t.String("role").Length(32).Default("operator")
			t.Boolean("email_notifications").Default(true)
			t.Timestamps()
			t.Unique("department_id", "operator_type", "operator_id")
			t.Index("operator_type", "operator_id")
		}},
		{"help_desk_categories", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("department_id").References("help_desk_departments").CascadeOnDelete()
			t.BigInteger("parent_id").Nullable()
			t.String("name")
			t.String("slug")
			t.Text("description").Nullable()
			t.Boolean("is_active").Default(true)
			t.Integer("sort_order").Default(0)
			t.Timestamps()
			t.Unique("department_id", "slug")
		}},
		{"help_desk_sla_policies", func(t *schema.Blueprint) {
			t.ID()
			t.BigInteger("department_id").Nullable()
			t.String("priority").Length(16).Nullable()
			t.Integer("first_response_minutes")
			t.Integer("resolution_minutes")
			t.JSON("business_hours").Nullable()
			t.Boolean("is_active").Default(true)
			t.Timestamps()
		}},
		{"help_desk_tickets", func(t *schema.Blueprint) {
			t.ID()
			t.String("uuid").Length(36).Unique()
			t.String("reference_number").Length(64).Unique()
			t.ForeignID("department_id").References("help_desk_departments")
			t.BigInteger("category_id").Nullable()
			t.String("user_type")
			t.String("user_id")
			t.String("assigned_to_type").Nullable()
			t.String("assigned_to_id").Nullable()
			t.String("title")
			t.LongText("description")
			t.String("status").Length(32).Default("open")
			t.String("priority").Length(16).Default("medium")
			t.String("source").Length(32).Default("web")
			t.String("app_key").Length(64).Nullable()
			t.String("company_id").Length(64).Nullable()
			t.BigInteger("sla_policy_id").Nullable()
			for _, c := range []string{"closed_at", "due_at", "last_replied_at", "first_response_at",
				"sla_first_response_due_at", "sla_resolution_due_at", "sla_paused_at"} {
				t.Timestamp(c).Nullable()
			}
			t.Integer("total_sla_paused_minutes").Default(0)
			t.Timestamp("sla_first_response_breached_at").Nullable()
			t.Timestamp("sla_resolution_breached_at").Nullable()
			t.JSON("metadata").Nullable()
			t.Timestamps()
			t.Index("user_type", "user_id")
			t.Index("assigned_to_type", "assigned_to_id")
			t.Index("status", "priority")
			t.Index("department_id", "status")
			t.Index("app_key")
			t.Index("company_id")
		}},
		{"help_desk_ticket_comments", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("ticket_id").References("help_desk_tickets").CascadeOnDelete()
			t.String("author_type").Nullable()
			t.String("author_id").Nullable()
			t.LongText("body")
			t.String("comment_type").Length(16).Default("reply")
			t.Boolean("is_internal").Default(false)
			t.JSON("metadata").Nullable()
			t.Timestamps()
			t.Index("author_type", "author_id")
		}},
		{"help_desk_ticket_attachments", func(t *schema.Blueprint) {
			t.ID()
			t.String("uuid").Length(36).Unique()
			t.ForeignID("ticket_id").References("help_desk_tickets").CascadeOnDelete()
			t.BigInteger("comment_id").Nullable()
			t.String("uploaded_by_type")
			t.String("uploaded_by_id")
			t.String("file_name")
			t.String("file_path").Length(512)
			t.String("disk").Length(32).Default("local")
			t.String("mime_type").Length(128).Nullable()
			t.BigInteger("file_size")
			t.Timestamps()
		}},
		{"help_desk_ticket_history", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("ticket_id").References("help_desk_tickets").CascadeOnDelete()
			t.String("performer_type").Nullable()
			t.String("performer_id").Nullable()
			t.String("action").Length(64)
			t.String("field").Length(64).Nullable()
			t.Text("old_value").Nullable()
			t.Text("new_value").Nullable()
			t.Text("description").Nullable()
			t.JSON("metadata").Nullable()
			t.Timestamp("logged_at")
			t.Index("ticket_id", "logged_at")
		}},
		{"help_desk_ticket_watchers", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("ticket_id").References("help_desk_tickets").CascadeOnDelete()
			t.String("watcher_type")
			t.String("watcher_id")
			t.Timestamp("watched_at")
			t.Unique("ticket_id", "watcher_type", "watcher_id")
		}},
	}
	for _, table := range tables {
		if err := schema.Create(ctx, table.name, table.build); err != nil {
			return err
		}
	}
	return nil
}}}
