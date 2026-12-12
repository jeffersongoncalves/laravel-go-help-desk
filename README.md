![Laravel Go Help Desk](banners/laravel-go-help-desk.png)

# Laravel Go Help Desk

[![Release](https://img.shields.io/github/v/release/jeffersongoncalves/laravel-go-help-desk?style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-help-desk/releases)
[![Tests](https://img.shields.io/github/actions/workflow/status/jeffersongoncalves/laravel-go-help-desk/tests.yml?branch=main&label=tests&style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-help-desk/actions/workflows/tests.yml)
[![License](https://img.shields.io/github/license/jeffersongoncalves/laravel-go-help-desk?style=flat-square)](LICENSE.md)

Help desk and ticketing for [Laravel for Go](https://go.laravel.com): tickets with departments, categories, comments (replies, internal notes, system comments), attachments, watchers, an audit history, status rules, SLA policies (business hours, pauses, breach checks), canned responses, a knowledge base, inbound email (Mailgun, SendGrid, Resend, Postmark) and a signed HTTP API for satellite apps. Every change dispatches an event.

Go port of [jeffersongoncalves/laravel-help-desk](https://github.com/jeffersongoncalves/laravel-help-desk). Every operation returns an `error`; a disallowed status change, file type or file size is a `*web.Error` with status 422.

> Laravel for Go is in beta (0.x). This module follows it and may break with it until 1.0.

## Installation

```bash
go get github.com/jeffersongoncalves/laravel-go-help-desk
```

```go
import hd "github.com/jeffersongoncalves/laravel-go-help-desk"

laravel.Options{
	Packages: []laravel.Package{hd.New()},
}
```

`Register` adds the migrations (thirteen `help_desk_*` tables), three commands, the inbound email job, the webhook routes and, with `APIClients`, the ticket API. Schedule the commands in the app:

```go
s.Command("help-desk:check-sla-breaches").EveryFiveMinutes()
s.Command("help-desk:close-stale").Daily()
s.Command("help-desk:clean-emails").Daily()
```

## Configuration

| Env | Default | Meaning |
|---|---|---|
| `HELPDESK_ALLOW_REOPEN` | `true` | Closed tickets may go back to open |
| `HELPDESK_AUTO_CLOSE_DAYS` | | `help-desk:close-stale` closes resolved tickets idle this long |
| `HELPDESK_APP_KEY` / `HELPDESK_APP_NAME` | | Stamped on tickets when several apps share the tables |
| `HELPDESK_ATTACHMENT_DISK` | `local` | |
| `HELPDESK_MAILGUN_SIGNING_KEY` | | Mailgun webhook signing key |
| `HELPDESK_SENDGRID_WEBHOOK_USERNAME` / `_PASSWORD` | | Basic auth of the SendGrid Inbound Parse URL |
| `HELPDESK_POSTMARK_WEBHOOK_USERNAME` / `_PASSWORD` | | Basic auth of the Postmark inbound URL |
| `HELPDESK_RESEND_WEBHOOK_SECRET` | | Resend (Svix) signing secret, `whsec_...` |
| `HELPDESK_RESEND_API_KEY` | `RESEND_API_KEY` | Fetches the body Resend's webhook leaves out |
| `HELPDESK_STORE_RAW_PAYLOAD` | `false` | Keep the webhook body on the inbound email |
| `HELPDESK_API_TOLERANCE` | `300` | Seconds a signed API request's timestamp may drift |
| `HELPDESK_API_MAX_INLINE_ATTACHMENT` | `2048` | KB cap of a base64 attachment sent over the API |
| `HELPDESK_API_URL` / `HELPDESK_API_SECRET` / `HELPDESK_API_TIMEOUT` | timeout `10` | Satellite side: the central API and this app's secret (its key is `HELPDESK_APP_KEY`) |

The rest (reference prefix `HD`, default status and priority, attachment path, allowed extensions, 10 MB limit, webhook prefix `help-desk/webhooks` and its 60/min throttle, 30-day inbound retention, `ResolveRequester`, `CannedVariables`) is set in code: `hd.New(func(cfg *hd.Config) { cfg.ReferencePrefix = "SUP" })`.

## Usage

Requesters, operators and authors are `hd.Actor`s: a kind label and an id of any key type, plus a name and email copied into metadata.

```go
ada := hd.NewActor("User", user.ID).Named(user.Name, user.Email)
bob := hd.NewActor("Operator", operator.ID)

support, err := hd.MakeDepartment(r, "Customer Support", "")
support.AddOperator(r, bob, "lead")

ticket, err := hd.OpenTicket(r, ada, hd.NewTicket{
	DepartmentID: support.ID, Title: "Can't log in", Description: "Reset link expired",
	Priority: hd.High, CompanyName: "Acme",
}) // ticket.ReferenceNumber == "HD-00001", SLA due dates set

ticket.Reply(r, bob, "Sent a new link")      // first reply by someone else = SLA first response
ticket.Note(r, bob, "Checking the mailer")   // internal
ticket.ChangeStatus(r, hd.Pending, &bob)     // Pending / OnHold pause the resolution SLA
ticket.Assign(r, bob, nil)
ticket.Attach(r, ada, "invoice.pdf", contents, nil)
ticket.Watch(r, bob)
ticket.Close(r, &bob)
ticket.Reopen(r, &ada)

mine, err := hd.OpenedBy(ada).Get(r)
queue, err := hd.Unassigned().Get(r)
history, err := ticket.History(r)
```

### SLA policies

Create `hd.SLAPolicy` rows (`model.Create`). The most specific active policy wins: department + priority, department only, priority only, then a generic one. `BusinessHours` (`{"mon": {"09:00", "18:00"}, ...}`, UTC) makes due dates count only open minutes; without it the clock runs 24/7. `hd.CheckBreaches` flags each breach once and dispatches `SLAFirstResponseBreached` / `SLAResolutionBreached`.

### Canned responses and knowledge base

```go
replies, err := hd.CannedResponses(&ticket.DepartmentID).Get(r) // active, for the department + global ones
text, err := replies[0].Render(r, ticket, &bob)                  // {ticket_code} {user_name} {agent_name} {department}

article, err := hd.MakeKbArticle(r, hd.KbArticle{Title: "Reset your password", Body: "...", IsPublished: true})
found, err := hd.SearchKnowledgeBase(r, "password", nil) // published, title or body, case insensitive
article.RecordView(r)
```

Extra placeholders: `cfg.CannedVariables = map[string]hd.CannedVariable{"order": func(ctx, t, agent) (string, error) {...}}`. A custom name never overrides a core one; an unknown placeholder stays as written.

### Inbound email

Point the provider at `POST /help-desk/webhooks/{mailgun,sendgrid,resend,postmark}`. Each route fails closed (403) until its secret is set. An email is stored once per Message-ID and a queued `ProcessInboundEmail` job turns it into a reply (matched by In-Reply-To, References, then a reference number in the subject) or a new ticket with source `email`, in the department of the `hd.EmailChannel` it was sent to, else the first active department. Bodies are stored as escaped text, never as markup. Tell the package who the sender is:

```go
hd.New(func(cfg *hd.Config) {
	cfg.ResolveRequester = func(ctx context.Context, email, name string) (*hd.Actor, error) {
		user, err := model.Query[User]().WhereEq("email", email).First(ctx)
		if db.IsNotFound(err) {
			return nil, nil // the email is marked failed
		}
		a := hd.NewActor("User", user.ID).Named(user.Name, user.Email)
		return &a, err
	}
})
```

There is no IMAP poller: feed messages from any other source with `hd.StoreInbound(ctx, "imap", hd.InboundMessage{...})`.

### Ticket API for satellite apps

An app without the help desk database reaches a central one over signed HTTP. On the central app, list the satellites:

```go
cfg.APIClients = map[string]hd.APIClient{
	"portal": {Secrets: []string{current, previous}, ActorTypes: []string{"PortalUser"}},
}
```

That adds `/help-desk/api`: `GET|POST tickets`, `GET tickets/by-reference?reference=`, `GET|PATCH tickets/{uuid}`, `POST tickets/{uuid}/status` (open or closed only), `POST tickets/{uuid}/comments` (public replies only), `GET|POST tickets/{uuid}/attachments`, `GET tickets/{uuid}/attachments/{uuid}`, `GET departments`, `GET departments/{id}/categories`. Each request is signed with HMAC-SHA256 over the app key, method, request URI, timestamp, nonce and body hash (`hd.Signature`, headers `X-HelpDesk-*`); a stale timestamp, a reused nonce or a wrong signature is one generic 401. A satellite only sees its own tickets (another app's are 404) and may only act as its `ActorTypes`.

On the satellite, set `HELPDESK_APP_KEY`, `HELPDESK_API_URL` (`https://desk.example.com/help-desk/api`) and `HELPDESK_API_SECRET`, then:

```go
remote := hd.RemoteFrom(r)
ticket, err := remote.OpenTicket(r, pat, hd.NewRemoteTicket{DepartmentID: 1, Title: "Printer", Description: "Jammed"})
mine, page, err := remote.Tickets(r, pat, "", 1, 15)
remote.Reply(r, pat, ticket.UUID, "Any news?")
remote.Attach(r, pat, ticket.UUID, "log.txt", "text/plain", contents)
remote.ChangeStatus(r, pat, ticket.UUID, hd.Closed)
```

A non-2xx answer is an `*hd.APIError` with its status.

### Events

`TicketCreated`, `TicketStatusChanged`, `TicketPriorityChanged`, `TicketAssigned`, `TicketUnassigned`, `TicketClosed`, `TicketReopened`, `CommentAdded`, `AttachmentAdded`, `AttachmentRemoved`, `SLAFirstResponseBreached`, `SLAResolutionBreached`, `InboundEmailReceived`, `InboundEmailProcessed`.

## Testing

```bash
go test ./...
```

## License

The MIT License (MIT). See [LICENSE](LICENSE.md).
