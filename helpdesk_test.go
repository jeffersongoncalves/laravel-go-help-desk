package helpdesk_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/eventtest"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/web"

	hd "github.com/jeffersongoncalves/laravel-go-help-desk"
)

func newApp(t *testing.T, with ...laraveltest.Option) *laraveltest.Client {
	t.Helper()
	return laraveltest.New(t, laravel.Options{
		Drivers:  []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{hd.New()},
	}, append([]laraveltest.Option{laraveltest.Env(map[string]string{
		"DATABASE_URL":     "sqlite::memory:",
		"HELPDESK_APP_KEY": "shop",
	}), laraveltest.RefreshDatabase}, with...)...)
}

var (
	ada = hd.NewActor("User", 1).Named("Ada", "ada@acme.com")
	bob = hd.NewActor("Operator", 7).Named("Bob", "")
)

func policy(t *testing.T, ctx context.Context, department *int64, priority *string, minutes int) hd.SLAPolicy {
	t.Helper()
	p := hd.SLAPolicy{DepartmentID: department, Priority: priority, FirstResponseMinutes: minutes, ResolutionMinutes: minutes * 4, IsActive: true}
	if err := model.Create(ctx, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestATicketGoesThroughItsLife(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()
	events := eventtest.New(client)

	support, err := hd.MakeDepartment(ctx, "Customer Support", "")
	must(t, err)
	if support.Slug != "customer-support" {
		t.Errorf("slug = %q", support.Slug)
	}
	must(t, support.AddOperator(ctx, bob, "operator"))
	must(t, support.AddOperator(ctx, bob, "lead"))
	operators, err := support.Operators(ctx)
	must(t, err)
	if len(operators) != 1 || operators[0].Role != "lead" {
		t.Errorf("operators = %+v", operators)
	}
	if ok, _ := support.HasOperator(ctx, bob); !ok {
		t.Error("bob is not an operator")
	}

	policy(t, ctx, nil, nil, 600)
	high := "high"
	specific := policy(t, ctx, &support.ID, &high, 60)

	ticket, err := hd.OpenTicket(ctx, ada, hd.NewTicket{DepartmentID: support.ID, Title: "Can't log in",
		Description: "Reset link expired", Priority: hd.High, CompanyName: "Acme"})
	must(t, err)
	if ticket.ReferenceNumber != fmt.Sprintf("HD-%05d", ticket.ID) || ticket.CurrentStatus() != hd.Open ||
		ticket.AppKey == nil || *ticket.AppKey != "shop" {
		t.Errorf("ticket = %s %s %v", ticket.ReferenceNumber, ticket.Status, ticket.AppKey)
	}
	if ticket.SLAPolicyID == nil || *ticket.SLAPolicyID != specific.ID {
		t.Errorf("policy = %v, want the most specific %d", ticket.SLAPolicyID, specific.ID)
	}
	if d := ticket.SLAFirstResponseDueAt.Sub(ticket.CreatedAt); d.Round(time.Second) != time.Hour {
		t.Errorf("first response due after %s", d)
	}
	meta := ticket.Metadata.V
	if meta["requester"].(map[string]any)["name"] != "Ada" || meta["company"].(map[string]any)["name"] != "Acme" {
		t.Errorf("metadata = %v", meta)
	}
	events.AssertDispatched[hd.TicketCreated]()

	// Requester replies and internal notes aren't a first response.
	_, err = ticket.Reply(ctx, ada, "Any news?")
	must(t, err)
	_, err = ticket.Note(ctx, bob, "Checking the mailer")
	must(t, err)
	if ticket.FirstResponseAt != nil {
		t.Error("first response set by the requester or a note")
	}
	_, err = ticket.Reply(ctx, bob, "Sent a new link")
	must(t, err)
	if ticket.FirstResponseAt == nil {
		t.Error("operator reply is not the first response")
	}
	public, _ := ticket.Comments(ctx, false)
	all, _ := ticket.Comments(ctx, true)
	if len(public) != 2 || len(all) != 3 {
		t.Errorf("comments = %d public, %d all", len(public), len(all))
	}
	events.AssertDispatchedTimes[hd.CommentAdded](3)

	// Pending pauses the resolution clock; resuming clears the pause.
	must(t, ticket.ChangeStatus(ctx, hd.Pending, &bob))
	if ticket.SLAPausedAt == nil {
		t.Error("pending did not pause the SLA")
	}
	must(t, ticket.ChangeStatus(ctx, hd.InProgress, &bob))
	if ticket.SLAPausedAt != nil {
		t.Error("in progress did not resume the SLA")
	}

	must(t, ticket.Assign(ctx, bob, nil))
	if a := ticket.Assignee(); a == nil || *a != hd.NewActor("Operator", 7) {
		t.Errorf("assignee = %v", a)
	}
	if n, _ := hd.AssignedTo(bob).Count(ctx); n != 1 {
		t.Errorf("assigned to bob = %d", n)
	}
	must(t, ticket.Unassign(ctx, nil))
	if n, _ := hd.Unassigned().Count(ctx); n != 1 {
		t.Errorf("unassigned = %d", n)
	}

	must(t, ticket.Close(ctx, &bob))
	if ticket.ClosedAt == nil {
		t.Error("closed_at not set")
	}
	var refused *web.Error
	if err := ticket.ChangeStatus(ctx, hd.Pending, nil); !errors.As(err, &refused) || refused.Status != 422 {
		t.Errorf("closed -> pending = %v, want a 422", err)
	}
	must(t, ticket.Reopen(ctx, &ada))
	if ticket.ClosedAt != nil {
		t.Error("closed_at kept after reopening")
	}
	events.AssertDispatched[hd.TicketClosed]()
	events.AssertDispatched[hd.TicketReopened]()
	events.AssertDispatched(func(e hd.TicketStatusChanged) bool { return e.From == hd.Pending && e.To == hd.InProgress })

	must(t, ticket.ChangePriority(ctx, hd.Urgent, nil))
	history, err := ticket.History(ctx)
	must(t, err)
	var actions []string
	for _, h := range history {
		actions = append(actions, h.Action)
	}
	for _, action := range []hd.HistoryAction{hd.ActionCreated, hd.ActionCommentAdded, hd.ActionStatusChanged, hd.ActionAssigned,
		hd.ActionUnassigned, hd.ActionClosed, hd.ActionReopened, hd.ActionPriorityChanged} {
		if !slices.Contains(actions, string(action)) {
			t.Errorf("%s not logged: %v", action, actions)
		}
	}

	must(t, ticket.Watch(ctx, bob))
	must(t, ticket.Watch(ctx, bob))
	if w, _ := ticket.Watchers(ctx); len(w) != 1 || w[0] != hd.NewActor("Operator", 7) {
		t.Errorf("watchers = %v", w)
	}
	must(t, ticket.Unwatch(ctx, bob))
	if w, _ := ticket.Watchers(ctx); len(w) != 0 {
		t.Errorf("watchers after unwatch = %v", w)
	}

	if n, _ := hd.OpenedBy(ada).Count(ctx); n != 1 {
		t.Errorf("opened by ada = %d", n)
	}
	if _, err := hd.FindByReference(ctx, ticket.ReferenceNumber); err != nil {
		t.Error(err)
	}
	if _, err := hd.FindByUUID(ctx, ticket.UUID); err != nil {
		t.Error(err)
	}
}

func TestAttachmentsAreCheckedStoredAndRemoved(t *testing.T) {
	client := newApp(t, laraveltest.FakeDisk("local"))
	ctx := client.Context()
	support, err := hd.MakeDepartment(ctx, "Support", "")
	must(t, err)
	ticket, err := hd.OpenTicket(ctx, ada, hd.NewTicket{DepartmentID: support.ID, Title: "Invoice", Description: "Wrong total"})
	must(t, err)

	attachment, err := ticket.Attach(ctx, ada, `..\..\Invoice.PDF`, []byte("%PDF"), nil)
	must(t, err)
	if attachment.FileName != "Invoice.PDF" || attachment.FileSize != 4 ||
		!strings.HasPrefix(attachment.FilePath, "help-desk/attachments/"+ticket.UUID+"/") {
		t.Errorf("attachment = %+v", attachment)
	}
	client.Disk("local").AssertExists(attachment.FilePath)
	if contents, err := attachment.Contents(ctx); err != nil || string(contents) != "%PDF" {
		t.Errorf("contents = %q, %v", contents, err)
	}
	if _, err := ticket.Attach(ctx, ada, "virus.exe", []byte("MZ"), nil); err == nil {
		t.Error("exe accepted")
	}
	if list, _ := ticket.Attachments(ctx); len(list) != 1 {
		t.Errorf("attachments = %d", len(list))
	}

	path := attachment.FilePath
	must(t, attachment.Remove(ctx, &bob))
	client.Disk("local").AssertMissing(path)
	if list, _ := ticket.Attachments(ctx); len(list) != 0 {
		t.Errorf("attachments after remove = %d", len(list))
	}
}

func TestBreachesAreFlaggedOnceAndStaleTicketsClose(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()
	events := eventtest.New(client)
	support, err := hd.MakeDepartment(ctx, "Support", "")
	must(t, err)
	policy(t, ctx, nil, nil, 30)
	ticket, err := hd.OpenTicket(ctx, ada, hd.NewTicket{DepartmentID: support.ID, Title: "Down", Description: "Site is down"})
	must(t, err)
	must(t, model.Update(ctx, &ticket, db.Values{"sla_first_response_due_at": time.Now().Add(-time.Minute)}))

	if b, err := hd.CheckBreaches(ctx, true); err != nil || len(b.FirstResponse) != 1 {
		t.Fatalf("dry run = %+v, %v", b, err)
	}
	if b, _ := hd.CheckBreaches(ctx, false); len(b.FirstResponse) != 1 {
		t.Errorf("first check = %d", len(b.FirstResponse))
	}
	if b, _ := hd.CheckBreaches(ctx, false); len(b.FirstResponse) != 0 {
		t.Errorf("flagged twice: %d", len(b.FirstResponse))
	}
	events.AssertDispatchedTimes[hd.SLAFirstResponseBreached](1)

	must(t, ticket.ChangeStatus(ctx, hd.Resolved, nil))
	time.Sleep(1100 * time.Millisecond)
	if stale, _ := hd.CloseStale(ctx, 0, hd.Resolved, true); len(stale) != 1 {
		t.Errorf("dry run stale = %d", len(stale))
	}
	closed, err := hd.CloseStale(ctx, 0, hd.Resolved, false)
	must(t, err)
	if len(closed) != 1 || closed[0].CurrentStatus() != hd.Closed {
		t.Errorf("closed = %+v", closed)
	}
}

func TestBusinessMinutesSkipClosedHours(t *testing.T) {
	hours := hd.BusinessHours{}
	for _, day := range []string{"mon", "tue", "wed", "thu", "fri"} {
		hours[day] = [2]string{"09:00", "18:00"}
	}
	at := func(s string) time.Time { v, _ := time.Parse(time.RFC3339, s); return v }
	// 2024-01-05 is a Friday: one hour left that day, the second one Monday from 09:00.
	friday := at("2024-01-05T17:00:00Z")
	for _, c := range []struct {
		start   time.Time
		minutes int
		hours   hd.BusinessHours
		want    string
	}{
		{friday, 120, hours, "2024-01-08T10:00:00Z"},
		{at("2024-01-08T06:00:00Z"), 30, hours, "2024-01-08T09:30:00Z"},
		{friday, 120, nil, "2024-01-05T19:00:00Z"},
	} {
		if got, err := hd.AddBusinessMinutes(c.start, c.minutes, c.hours); err != nil || !got.Equal(at(c.want)) {
			t.Errorf("%s + %d = %s, %v; want %s", c.start, c.minutes, got, err, c.want)
		}
	}
	never := hd.BusinessHours{"someday": {"09:00", "18:00"}}
	if _, err := hd.AddBusinessMinutes(friday, 10, never); !errors.Is(err, hd.ErrNoOpenDay) {
		t.Errorf("no open day = %v", err)
	}
}
