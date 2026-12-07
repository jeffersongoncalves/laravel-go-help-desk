![Laravel Go Help Desk](banners/laravel-go-help-desk.png)

# Laravel Go Help Desk

[![Release](https://img.shields.io/github/v/release/jeffersongoncalves/laravel-go-help-desk?style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-help-desk/releases)
[![Tests](https://img.shields.io/github/actions/workflow/status/jeffersongoncalves/laravel-go-help-desk/tests.yml?branch=main&label=tests&style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-help-desk/actions/workflows/tests.yml)
[![License](https://img.shields.io/github/license/jeffersongoncalves/laravel-go-help-desk?style=flat-square)](LICENSE.md)

Help desk and ticketing for [Laravel for Go](https://go.laravel.com): tickets with departments, categories, comments (replies, internal notes, system comments), attachments, watchers, an audit history, status rules and SLA policies (business hours, pauses, breach checks). Every change dispatches an event.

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

`Register` adds the migration (nine `help_desk_*` tables) and two commands. Schedule them in the app:

```go
s.Command("help-desk:check-sla-breaches").EveryFiveMinutes()
s.Command("help-desk:close-stale").Daily()
```

## Configuration

| Env | Default | Meaning |
|---|---|---|
| `HELPDESK_ALLOW_REOPEN` | `true` | Closed tickets may go back to open |
| `HELPDESK_AUTO_CLOSE_DAYS` | | `help-desk:close-stale` closes resolved tickets idle this long |
| `HELPDESK_APP_KEY` / `HELPDESK_APP_NAME` | | Stamped on tickets when several apps share the tables |
| `HELPDESK_ATTACHMENT_DISK` | `local` | |

The rest (reference prefix `HD`, default status and priority, attachment path, allowed extensions, 10 MB limit) is set in code: `hd.New(func(cfg *hd.Config) { cfg.ReferencePrefix = "SUP" })`.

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

### Events

`TicketCreated`, `TicketStatusChanged`, `TicketPriorityChanged`, `TicketAssigned`, `TicketUnassigned`, `TicketClosed`, `TicketReopened`, `CommentAdded`, `AttachmentAdded`, `AttachmentRemoved`, `SLAFirstResponseBreached`, `SLAResolutionBreached`.

## Testing

```bash
go test ./...
```

## License

The MIT License (MIT). See [LICENSE](LICENSE.md).
