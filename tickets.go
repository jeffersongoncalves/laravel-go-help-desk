package helpdesk

import (
	"cmp"
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/storage"
	"go.laravel.com/str"
)

type entry struct {
	action      HistoryAction
	by          *Actor
	field       string
	old, new    string
	description string
}

func logEntry(ctx context.Context, ticketID int64, e entry) error {
	h := TicketHistory{TicketID: ticketID, Action: string(e.action), Field: opt(e.field), OldValue: opt(e.old),
		NewValue: opt(e.new), Description: opt(e.description), LoggedAt: time.Now()}
	if e.by != nil {
		h.PerformerType, h.PerformerID = &e.by.Kind, &e.by.ID
		if s := e.by.Snapshot(); len(s) > 0 {
			h.Metadata = ptr(db.NewJSON(map[string]any{"performer": s}))
		}
	}
	return model.Create(ctx, &h)
}

// NewTicket is what a new ticket needs.
type NewTicket struct {
	DepartmentID int64
	CategoryID   *int64
	Title        string
	Description  string
	// Priority "" = the configured default (medium).
	Priority TicketPriority
	// Source "" = web.
	Source    string
	CompanyID string
	// CompanyName is stored as metadata.company.name (there's no companies table).
	CompanyName string
	DueAt       *time.Time
	// EmailMessageID is the Message-ID of the email that opened the ticket, for threading replies.
	EmailMessageID string
	// AppKey "" = Config.AppKey. The API sets the calling app's key.
	AppKey string
	// Metadata is extra metadata; requester, company and app are set by the package.
	Metadata map[string]any
}

// OpenTicket opens a ticket for requester: reference number, SLA due dates, created history,
// TicketCreated.
func OpenTicket(ctx context.Context, requester Actor, n NewTicket) (Ticket, error) {
	cfg := settings(ctx)
	metadata := map[string]any{}
	for k, v := range n.Metadata {
		metadata[k] = v
	}
	metadata["requester"] = requester.Snapshot()
	if strings.TrimSpace(n.CompanyName) != "" {
		metadata["company"] = map[string]any{"name": n.CompanyName}
	}
	appKey := cmp.Or(n.AppKey, cfg.AppKey)
	if appKey != "" {
		app := map[string]any{"key": appKey}
		if cfg.AppName != "" && appKey == cfg.AppKey {
			app["name"] = cfg.AppName
		}
		metadata["app"] = app
	}
	priority, source := n.Priority, n.Source
	if priority == "" {
		priority = cfg.DefaultPriority
	}
	if source == "" {
		source = "web"
	}
	uuid := str.UUID()
	t := Ticket{UUID: uuid, ReferenceNumber: "TMP-" + uuid, DepartmentID: n.DepartmentID, CategoryID: n.CategoryID,
		UserType: requester.Kind, UserID: requester.ID, Title: n.Title, Description: n.Description,
		Status: string(cfg.DefaultStatus), Priority: string(priority), Source: source, AppKey: opt(appKey),
		CompanyID: opt(n.CompanyID), DueAt: n.DueAt, EmailMessageID: opt(n.EmailMessageID), Metadata: ptr(db.NewJSON(metadata))}
	if err := model.Create(ctx, &t); err != nil {
		return t, err
	}
	// From the id, so concurrent inserts never share a number.
	if err := model.Update(ctx, &t, db.Values{"reference_number": fmt.Sprintf("%s-%05d", cfg.ReferencePrefix, t.ID)}); err != nil {
		return t, err
	}
	if err := applySLA(ctx, &t); err != nil {
		return t, err
	}
	if err := logEntry(ctx, t.ID, entry{action: ActionCreated, by: &requester, description: "Ticket created."}); err != nil {
		return t, err
	}
	return t, emit(ctx, TicketCreated{Ticket: t})
}

// CurrentStatus is the ticket's status.
func (t *Ticket) CurrentStatus() TicketStatus { return TicketStatus(t.Status) }

// CurrentPriority is the ticket's priority.
func (t *Ticket) CurrentPriority() TicketPriority { return TicketPriority(t.Priority) }

// Requester is who opened the ticket.
func (t *Ticket) Requester() Actor { return Actor{Kind: t.UserType, ID: t.UserID} }

// Assignee is the assigned operator, or nil.
func (t *Ticket) Assignee() *Actor {
	if t.AssignedToType == nil || t.AssignedToID == nil {
		return nil
	}
	return &Actor{Kind: *t.AssignedToType, ID: *t.AssignedToID}
}

// ChangeStatus moves the ticket to to when the transition is allowed (a 422 error otherwise).
// Closing stamps closed_at; reopening clears it. Pending/OnHold pause the resolution SLA.
func (t *Ticket) ChangeStatus(ctx context.Context, to TicketStatus, by *Actor) error {
	from := t.CurrentStatus()
	if from == to {
		return nil
	}
	if !from.CanTransitionTo(to, settings(ctx).AllowReopen) {
		return invalid("Cannot transition ticket from %s to %s.", from, to)
	}
	reopened := from == Closed && to == Open
	values := db.Values{"status": string(to)}
	if to == Closed {
		values["closed_at"] = time.Now()
	} else if reopened {
		values["closed_at"] = nil
	}
	if err := model.Update(ctx, t, values); err != nil {
		return err
	}
	if err := trackPause(ctx, t, from, to); err != nil {
		return err
	}
	if err := logEntry(ctx, t.ID, entry{action: ActionStatusChanged, by: by, field: "status", old: string(from), new: string(to),
		description: fmt.Sprintf("Status changed from %s to %s.", from, to)}); err != nil {
		return err
	}
	if err := emit(ctx, TicketStatusChanged{Ticket: *t, From: from, To: to, By: by}); err != nil {
		return err
	}
	if to == Closed {
		if err := logEntry(ctx, t.ID, entry{action: ActionClosed, by: by, description: "Ticket closed."}); err != nil {
			return err
		}
		if err := emit(ctx, TicketClosed{Ticket: *t, By: by}); err != nil {
			return err
		}
	}
	if reopened {
		if err := logEntry(ctx, t.ID, entry{action: ActionReopened, by: by, description: "Ticket reopened."}); err != nil {
			return err
		}
		return emit(ctx, TicketReopened{Ticket: *t, By: by})
	}
	return nil
}

// Close moves the ticket to Closed.
func (t *Ticket) Close(ctx context.Context, by *Actor) error { return t.ChangeStatus(ctx, Closed, by) }

// Reopen moves the ticket back to Open (a 422 error when reopening is disabled).
func (t *Ticket) Reopen(ctx context.Context, by *Actor) error { return t.ChangeStatus(ctx, Open, by) }

// ChangePriority sets the priority.
func (t *Ticket) ChangePriority(ctx context.Context, to TicketPriority, by *Actor) error {
	from := t.CurrentPriority()
	if from == to {
		return nil
	}
	if err := model.Update(ctx, t, db.Values{"priority": string(to)}); err != nil {
		return err
	}
	if err := logEntry(ctx, t.ID, entry{action: ActionPriorityChanged, by: by, field: "priority", old: string(from), new: string(to),
		description: fmt.Sprintf("Priority changed from %s to %s.", from, to)}); err != nil {
		return err
	}
	return emit(ctx, TicketPriorityChanged{Ticket: *t, From: from, To: to, By: by})
}

// Assign assigns the ticket to operator.
func (t *Ticket) Assign(ctx context.Context, operator Actor, by *Actor) error {
	if err := model.Update(ctx, t, db.Values{"assigned_to_type": operator.Kind, "assigned_to_id": operator.ID}); err != nil {
		return err
	}
	if err := logEntry(ctx, t.ID, entry{action: ActionAssigned, by: by, field: "assigned_to", new: operator.ID, description: "Ticket assigned."}); err != nil {
		return err
	}
	return emit(ctx, TicketAssigned{Ticket: *t, Operator: operator, By: by})
}

// Unassign clears the assignee.
func (t *Ticket) Unassign(ctx context.Context, by *Actor) error {
	var old string
	if t.AssignedToID != nil {
		old = *t.AssignedToID
	}
	if err := model.Update(ctx, t, db.Values{"assigned_to_type": nil, "assigned_to_id": nil}); err != nil {
		return err
	}
	if err := logEntry(ctx, t.ID, entry{action: ActionUnassigned, by: by, field: "assigned_to", old: old, description: "Ticket unassigned."}); err != nil {
		return err
	}
	return emit(ctx, TicketUnassigned{Ticket: *t, By: by})
}

func (t *Ticket) comment(ctx context.Context, author *Actor, body string, kind CommentType, emailMessageID string) (TicketComment, error) {
	c := TicketComment{TicketID: t.ID, Body: body, CommentType: string(kind), IsInternal: kind == Note, EmailMessageID: opt(emailMessageID)}
	if author != nil {
		c.AuthorType, c.AuthorID = &author.Kind, &author.ID
		c.Metadata = ptr(db.NewJSON(map[string]any{"author": author.Snapshot()}))
	}
	if err := model.Create(ctx, &c); err != nil || kind == System {
		return c, err
	}
	if err := model.Update(ctx, t, db.Values{"last_replied_at": time.Now()}); err != nil {
		return c, err
	}
	if err := recordFirstResponse(ctx, t, kind, author); err != nil {
		return c, err
	}
	if err := logEntry(ctx, t.ID, entry{action: ActionCommentAdded, by: author,
		description: fmt.Sprintf("Comment added (type: %s).", kind)}); err != nil {
		return c, err
	}
	return c, emit(ctx, CommentAdded{Ticket: *t, Comment: c})
}

// Reply adds a public reply. The first one from someone other than the requester is the SLA
// first response.
func (t *Ticket) Reply(ctx context.Context, author Actor, body string) (TicketComment, error) {
	return t.comment(ctx, &author, body, Reply, "")
}

// Note adds an internal note, never a first response.
func (t *Ticket) Note(ctx context.Context, author Actor, body string) (TicketComment, error) {
	return t.comment(ctx, &author, body, Note, "")
}

// SystemComment adds a comment without an author: no event, history or last_replied_at.
func (t *Ticket) SystemComment(ctx context.Context, body string) (TicketComment, error) {
	return t.comment(ctx, nil, body, System, "")
}

// Comments lists comments, oldest first; internal notes only when includeInternal.
func (t *Ticket) Comments(ctx context.Context, includeInternal bool) ([]TicketComment, error) {
	q := model.Query[TicketComment]().WhereEq("ticket_id", t.ID)
	if !includeInternal {
		q = q.WhereEq("is_internal", false)
	}
	return q.OrderBy("id").Get(ctx)
}

// History lists the audit entries, oldest first.
func (t *Ticket) History(ctx context.Context) ([]TicketHistory, error) {
	return model.Query[TicketHistory]().WhereEq("ticket_id", t.ID).OrderBy("id").Get(ctx)
}

// Attachments lists the ticket's files.
func (t *Ticket) Attachments(ctx context.Context) ([]TicketAttachment, error) {
	return model.Query[TicketAttachment]().WhereEq("ticket_id", t.ID).OrderBy("id").Get(ctx)
}

// Attach stores a file on the attachment disk under <path>/<ticket uuid>/ and records it; comment
// may be nil. A disallowed extension or a file over the size limit is a 422 error.
func (t *Ticket) Attach(ctx context.Context, uploader Actor, fileName string, contents []byte, comment *TicketComment) (TicketAttachment, error) {
	cfg := settings(ctx)
	name := path.Base(strings.ReplaceAll(fileName, `\`, "/"))
	extension := strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
	if !slices.Contains(cfg.AllowedExtensions, extension) {
		return TicketAttachment{}, invalid("Files of type `%s` aren't allowed.", extension)
	}
	if len(contents) > cfg.MaxFileSizeKB*1024 {
		return TicketAttachment{}, invalid("Files may be at most %d KB.", cfg.MaxFileSizeKB)
	}
	uuid := str.UUID()
	filePath := strings.Trim(cfg.AttachmentPath, "/") + "/" + t.UUID + "/" + uuid + "-" + name
	disk := storage.Use(cfg.AttachmentDisk)
	if err := disk.Put(ctx, filePath, contents); err != nil {
		return TicketAttachment{}, err
	}
	a := TicketAttachment{UUID: uuid, TicketID: t.ID, UploadedByType: uploader.Kind, UploadedByID: uploader.ID,
		FileName: name, FilePath: filePath, Disk: cfg.AttachmentDisk, FileSize: int64(len(contents))}
	if comment != nil {
		a.CommentID = &comment.ID
	}
	if mime, err := disk.MimeType(ctx, filePath); err == nil {
		a.MimeType = opt(mime)
	}
	if err := model.Create(ctx, &a); err != nil {
		return a, err
	}
	if err := logEntry(ctx, t.ID, entry{action: ActionAttachmentAdded, by: &uploader, description: "Attachment added: " + name + "."}); err != nil {
		return a, err
	}
	return a, emit(ctx, AttachmentAdded{Ticket: *t, Attachment: a})
}

func (t *Ticket) watchedBy(watcher Actor) *model.Builder[TicketWatcher] {
	return model.Query[TicketWatcher]().WhereEq("ticket_id", t.ID).WhereEq("watcher_type", watcher.Kind).WhereEq("watcher_id", watcher.ID)
}

// Watch follows the ticket (no-op when already watching).
func (t *Ticket) Watch(ctx context.Context, watcher Actor) error {
	if watching, err := t.watchedBy(watcher).Exists(ctx); err != nil || watching {
		return err
	}
	return model.Create(ctx, &TicketWatcher{TicketID: t.ID, WatcherType: watcher.Kind, WatcherID: watcher.ID, WatchedAt: time.Now()})
}

// Unwatch stops following the ticket.
func (t *Ticket) Unwatch(ctx context.Context, watcher Actor) error {
	_, err := t.watchedBy(watcher).Delete(ctx)
	return err
}

// Watchers lists who follows the ticket.
func (t *Ticket) Watchers(ctx context.Context) ([]Actor, error) {
	rows, err := model.Query[TicketWatcher]().WhereEq("ticket_id", t.ID).OrderBy("id").Get(ctx)
	actors := make([]Actor, len(rows))
	for i, w := range rows {
		actors[i] = Actor{Kind: w.WatcherType, ID: w.WatcherID}
	}
	return actors, err
}

// FindByUUID finds a ticket by its uuid (a *db.NotFoundError when none).
func FindByUUID(ctx context.Context, uuid string) (Ticket, error) {
	return model.Query[Ticket]().WhereEq("uuid", uuid).First(ctx)
}

// FindByReference finds a ticket by its reference number (a *db.NotFoundError when none).
func FindByReference(ctx context.Context, reference string) (Ticket, error) {
	return model.Query[Ticket]().WhereEq("reference_number", reference).First(ctx)
}

// OpenedBy are the tickets requester opened, newest first.
func OpenedBy(requester Actor) *model.Builder[Ticket] {
	return model.Query[Ticket]().WhereEq("user_type", requester.Kind).WhereEq("user_id", requester.ID).OrderByDesc("id")
}

// AssignedTo are the tickets assigned to operator.
func AssignedTo(operator Actor) *model.Builder[Ticket] {
	return model.Query[Ticket]().WhereEq("assigned_to_type", operator.Kind).WhereEq("assigned_to_id", operator.ID)
}

// Active are the tickets not resolved or closed.
func Active() *model.Builder[Ticket] {
	return model.Query[Ticket]().WhereNe("status", string(Resolved)).WhereNe("status", string(Closed))
}

// Unassigned are the active tickets nobody is assigned to.
func Unassigned() *model.Builder[Ticket] { return Active().WhereNull("assigned_to_id") }

// Contents returns the file's bytes.
func (a *TicketAttachment) Contents(ctx context.Context) ([]byte, error) {
	return storage.Use(a.Disk).Get(ctx, a.FilePath)
}

// Remove deletes the file and the row.
func (a *TicketAttachment) Remove(ctx context.Context, by *Actor) error {
	if err := storage.Use(a.Disk).Delete(ctx, a.FilePath); err != nil {
		return err
	}
	if err := logEntry(ctx, a.TicketID, entry{action: ActionAttachmentRemoved, by: by, description: "Attachment removed: " + a.FileName + "."}); err != nil {
		return err
	}
	ticket, err := model.Find[Ticket](ctx, a.TicketID)
	if err == nil {
		err = emit(ctx, AttachmentRemoved{Ticket: ticket, Attachment: *a, By: by})
	}
	if err != nil && !db.IsNotFound(err) {
		return err
	}
	return model.Delete(ctx, a)
}

// CloseStale closes tickets in status not updated for days days. dryRun only lists them.
func CloseStale(ctx context.Context, days int, status TicketStatus, dryRun bool) ([]Ticket, error) {
	cutoff := time.Now().AddDate(0, 0, -days)
	tickets, err := model.Query[Ticket]().WhereEq("status", string(status)).WhereLt("updated_at", cutoff).Get(ctx)
	if err != nil || dryRun {
		return tickets, err
	}
	for i := range tickets {
		if err := tickets[i].Close(ctx, nil); err != nil {
			return tickets[:i], err
		}
	}
	return tickets, nil
}

// MakeDepartment creates an active department; the slug comes from the name.
func MakeDepartment(ctx context.Context, name, description string) (Department, error) {
	d := Department{Name: name, Slug: str.Slug(name), Description: opt(description), IsActive: true}
	return d, model.Create(ctx, &d)
}

// ActiveDepartments are the active departments by sort_order.
func ActiveDepartments() *model.Builder[Department] {
	return model.Query[Department]().WhereEq("is_active", true).OrderBy("sort_order")
}

func (d *Department) operatorRow(operator Actor) *model.Builder[DepartmentOperator] {
	return model.Query[DepartmentOperator]().WhereEq("department_id", d.ID).
		WhereEq("operator_type", operator.Kind).WhereEq("operator_id", operator.ID)
}

// AddOperator adds operator (or changes their role).
func (d *Department) AddOperator(ctx context.Context, operator Actor, role string) error {
	row, err := d.operatorRow(operator).First(ctx)
	switch {
	case err == nil:
		return model.Update(ctx, &row, db.Values{"role": role})
	case db.IsNotFound(err):
		return model.Create(ctx, &DepartmentOperator{DepartmentID: d.ID, OperatorType: operator.Kind, OperatorID: operator.ID,
			Role: role, EmailNotifications: true})
	}
	return err
}

// RemoveOperator removes operator.
func (d *Department) RemoveOperator(ctx context.Context, operator Actor) error {
	_, err := d.operatorRow(operator).Delete(ctx)
	return err
}

// HasOperator reports whether operator belongs to the department.
func (d *Department) HasOperator(ctx context.Context, operator Actor) (bool, error) {
	return d.operatorRow(operator).Exists(ctx)
}

// Operators lists the department's operators.
func (d *Department) Operators(ctx context.Context) ([]DepartmentOperator, error) {
	return model.Query[DepartmentOperator]().WhereEq("department_id", d.ID).OrderBy("id").Get(ctx)
}

// Categories lists the department's active categories by sort_order.
func (d *Department) Categories(ctx context.Context) ([]Category, error) {
	return model.Query[Category]().WhereEq("department_id", d.ID).WhereEq("is_active", true).OrderBy("sort_order").Get(ctx)
}

// MakeCategory creates an active category in departmentID; the slug comes from the name.
func MakeCategory(ctx context.Context, departmentID int64, name string, parentID *int64) (Category, error) {
	c := Category{DepartmentID: departmentID, ParentID: parentID, Name: name, Slug: str.Slug(name), IsActive: true}
	return c, model.Create(ctx, &c)
}
