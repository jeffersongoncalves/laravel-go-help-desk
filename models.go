package helpdesk

import (
	"time"

	"go.laravel.com/db"
)

// Department groups tickets and operators.
type Department struct {
	ID          int64
	Name        string
	Slug        string
	Description *string
	Email       *string
	IsActive    bool
	SortOrder   int
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (Department) TableName() string { return "help_desk_departments" }

// DepartmentOperator is an operator of a department, with a role.
type DepartmentOperator struct {
	ID                 int64
	DepartmentID       int64
	OperatorType       string
	OperatorID         string
	Role               string
	EmailNotifications bool
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

func (DepartmentOperator) TableName() string { return "help_desk_department_operator" }

// Category belongs to a department, optionally under a parent category.
type Category struct {
	ID           int64
	DepartmentID int64
	ParentID     *int64
	Name         string
	Slug         string
	Description  *string
	IsActive     bool
	SortOrder    int
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

func (Category) TableName() string { return "help_desk_categories" }

// BusinessHours are {"mon": ["09:00", "18:00"], ...} in UTC; a missing day is closed.
type BusinessHours = map[string][2]string

// SLAPolicy holds first-response and resolution targets. The most specific active policy wins:
// department + priority, department only, priority only, then a generic one.
type SLAPolicy struct {
	ID                   int64
	DepartmentID         *int64
	Priority             *string
	FirstResponseMinutes int
	ResolutionMinutes    int
	BusinessHours        *db.JSON[BusinessHours]
	IsActive             bool
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

func (SLAPolicy) TableName() string { return "help_desk_sla_policies" }

// Ticket is a support request.
type Ticket struct {
	ID int64
	// UUID is the ticket's public id.
	UUID string `db:"uuid"`
	// ReferenceNumber is HD-00042, from the id once inserted.
	ReferenceNumber string
	DepartmentID    int64
	CategoryID      *int64
	UserType        string
	UserID          string
	AssignedToType  *string
	AssignedToID    *string
	Title           string
	Description     string
	// Status is a TicketStatus value; read it with CurrentStatus.
	Status string
	// Priority is a TicketPriority value; read it with CurrentPriority.
	Priority                   string
	Source                     string
	EmailMessageID             *string
	AppKey                     *string
	CompanyID                  *string
	SLAPolicyID                *int64 `db:"sla_policy_id"`
	ClosedAt                   *time.Time
	DueAt                      *time.Time
	LastRepliedAt              *time.Time
	FirstResponseAt            *time.Time
	SLAFirstResponseDueAt      *time.Time `db:"sla_first_response_due_at"`
	SLAResolutionDueAt         *time.Time `db:"sla_resolution_due_at"`
	SLAPausedAt                *time.Time `db:"sla_paused_at"`
	TotalSLAPausedMinutes      int        `db:"total_sla_paused_minutes"`
	SLAFirstResponseBreachedAt *time.Time `db:"sla_first_response_breached_at"`
	SLAResolutionBreachedAt    *time.Time `db:"sla_resolution_breached_at"`
	// Metadata holds the requester, company and app snapshots, plus anything the app adds.
	Metadata  *db.JSON[map[string]any]
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (Ticket) TableName() string { return "help_desk_tickets" }

// TicketComment is a reply, an internal note or a system comment.
type TicketComment struct {
	ID         int64
	TicketID   int64
	AuthorType *string
	AuthorID   *string
	Body       string
	// CommentType is a CommentType value.
	CommentType    string
	IsInternal     bool
	EmailMessageID *string
	Metadata       *db.JSON[map[string]any]
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

func (TicketComment) TableName() string { return "help_desk_ticket_comments" }

// TicketAttachment is a file stored on a disk.
type TicketAttachment struct {
	ID             int64
	UUID           string `db:"uuid"`
	TicketID       int64
	CommentID      *int64
	UploadedByType string
	UploadedByID   string
	FileName       string
	FilePath       string
	Disk           string
	MimeType       *string
	FileSize       int64
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

func (TicketAttachment) TableName() string { return "help_desk_ticket_attachments" }

// TicketHistory is one audit entry.
type TicketHistory struct {
	ID            int64
	TicketID      int64
	PerformerType *string
	PerformerID   *string
	// Action is a HistoryAction value.
	Action      string
	Field       *string
	OldValue    *string
	NewValue    *string
	Description *string
	Metadata    *db.JSON[map[string]any]
	LoggedAt    time.Time
}

func (TicketHistory) TableName() string { return "help_desk_ticket_history" }

// TicketWatcher follows a ticket.
type TicketWatcher struct {
	ID          int64
	TicketID    int64
	WatcherType string
	WatcherID   string
	WatchedAt   time.Time
}

func (TicketWatcher) TableName() string { return "help_desk_ticket_watchers" }

func ptr[T any](v T) *T { return &v }

func opt(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
