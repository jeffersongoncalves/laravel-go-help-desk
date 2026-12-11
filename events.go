package helpdesk

import (
	"context"

	"go.laravel.com/event"
)

// Events the help desk dispatches. Listen with the framework's event listeners. By is nil when
// nobody acted (a command, the system).

// TicketCreated is dispatched by OpenTicket.
type TicketCreated struct{ Ticket Ticket }

// TicketStatusChanged is dispatched by ChangeStatus.
type TicketStatusChanged struct {
	Ticket   Ticket
	From, To TicketStatus
	By       *Actor
}

// TicketPriorityChanged is dispatched by ChangePriority.
type TicketPriorityChanged struct {
	Ticket   Ticket
	From, To TicketPriority
	By       *Actor
}

// TicketAssigned is dispatched by Assign.
type TicketAssigned struct {
	Ticket   Ticket
	Operator Actor
	By       *Actor
}

// TicketUnassigned is dispatched by Unassign.
type TicketUnassigned struct {
	Ticket Ticket
	By     *Actor
}

// TicketClosed is dispatched when a ticket moves to Closed.
type TicketClosed struct {
	Ticket Ticket
	By     *Actor
}

// TicketReopened is dispatched when a closed ticket moves back to Open.
type TicketReopened struct {
	Ticket Ticket
	By     *Actor
}

// CommentAdded is dispatched for replies and notes (not system comments).
type CommentAdded struct {
	Ticket  Ticket
	Comment TicketComment
}

// AttachmentAdded is dispatched by Attach.
type AttachmentAdded struct {
	Ticket     Ticket
	Attachment TicketAttachment
}

// AttachmentRemoved is dispatched by TicketAttachment.Remove.
type AttachmentRemoved struct {
	Ticket     Ticket
	Attachment TicketAttachment
	By         *Actor
}

// SLAFirstResponseBreached is dispatched once per ticket by CheckBreaches.
type SLAFirstResponseBreached struct{ Ticket Ticket }

// SLAResolutionBreached is dispatched once per ticket by CheckBreaches.
type SLAResolutionBreached struct{ Ticket Ticket }

// InboundEmailReceived is dispatched when StoreInbound saves a new email.
type InboundEmailReceived struct{ Email InboundEmail }

// InboundEmailProcessed is dispatched when an email became a ticket or a reply.
type InboundEmailProcessed struct{ Email InboundEmail }

func emit(ctx context.Context, e any) error { return event.Dispatch(ctx, e) }
