package helpdesk

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/model"
)

// ErrNoOpenDay is returned by AddBusinessMinutes when the business hours have no usable window.
var ErrNoOpenDay = errors.New("helpdesk: SLA business_hours has no open day; cannot compute a due date")

var days = [7]string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

func minutesOf(clock string) (int, bool) {
	h, m, ok := strings.Cut(clock, ":")
	if len(m) > 2 {
		m = m[:2]
	}
	hours, err1 := strconv.Atoi(h)
	minutes, err2 := strconv.Atoi(m)
	return hours*60 + minutes, ok && err1 == nil && err2 == nil
}

// AddBusinessMinutes is start plus minutes, counting only minutes inside hours (UTC weekly
// windows). Empty hours = 24/7.
func AddBusinessMinutes(start time.Time, minutes int, hours BusinessHours) (time.Time, error) {
	if minutes < 0 {
		minutes = 0
	}
	if len(hours) == 0 {
		return start.Add(time.Duration(minutes) * time.Minute), nil
	}
	cursor := start.UTC()
	remaining := time.Duration(minutes) * time.Minute
	// A year of days either finishes or proves there's no open day.
	for range 366 {
		dayStart := time.Date(cursor.Year(), cursor.Month(), cursor.Day(), 0, 0, 0, 0, time.UTC)
		if window, ok := hours[days[dayStart.Weekday()]]; ok {
			open, ok1 := minutesOf(window[0])
			closing, ok2 := minutesOf(window[1])
			if ok1 && ok2 {
				openAt := dayStart.Add(time.Duration(open) * time.Minute)
				closeAt := dayStart.Add(time.Duration(closing) * time.Minute)
				if cursor.Before(openAt) {
					cursor = openAt
				}
				if cursor.Before(closeAt) {
					available := closeAt.Sub(cursor)
					if remaining <= available {
						return cursor.Add(remaining), nil
					}
					remaining -= available
				}
			}
		}
		cursor = dayStart.AddDate(0, 0, 1)
	}
	return time.Time{}, ErrNoOpenDay
}

func resolvePolicy(ctx context.Context, t *Ticket) (*SLAPolicy, error) {
	for _, c := range []struct{ department, priority bool }{{true, true}, {true, false}, {false, true}, {false, false}} {
		q := model.Query[SLAPolicy]().WhereEq("is_active", true)
		if c.department {
			q = q.WhereEq("department_id", t.DepartmentID)
		} else {
			q = q.WhereNull("department_id")
		}
		if c.priority {
			q = q.WhereEq("priority", t.Priority)
		} else {
			q = q.WhereNull("priority")
		}
		policy, err := q.OrderBy("id").First(ctx)
		if err == nil {
			return &policy, nil
		}
		if !db.IsNotFound(err) {
			return nil, err
		}
	}
	return nil, nil
}

// applySLA stamps a new ticket with its SLA policy and both due dates (no-op without a matching
// policy).
func applySLA(ctx context.Context, t *Ticket) error {
	policy, err := resolvePolicy(ctx, t)
	if err != nil || policy == nil {
		return err
	}
	var hours BusinessHours
	if policy.BusinessHours != nil {
		hours = policy.BusinessHours.V
	}
	first, err := AddBusinessMinutes(t.CreatedAt, policy.FirstResponseMinutes, hours)
	if err != nil {
		return err
	}
	resolution, err := AddBusinessMinutes(t.CreatedAt, policy.ResolutionMinutes, hours)
	if err != nil {
		return err
	}
	return model.Update(ctx, t, db.Values{"sla_policy_id": policy.ID,
		"sla_first_response_due_at": first, "sla_resolution_due_at": resolution})
}

// trackPause: Pending/OnHold pause the resolution clock; leaving them pushes the due date by the
// pause.
func trackPause(ctx context.Context, t *Ticket, from, to TicketStatus) error {
	switch {
	case to.PausesSLA() && !from.PausesSLA():
		return model.Update(ctx, t, db.Values{"sla_paused_at": time.Now()})
	case from.PausesSLA() && !to.PausesSLA() && t.SLAPausedAt != nil:
		paused := max(time.Since(*t.SLAPausedAt).Truncate(time.Minute), 0)
		values := db.Values{"total_sla_paused_minutes": t.TotalSLAPausedMinutes + int(paused.Minutes()), "sla_paused_at": nil}
		if t.SLAResolutionDueAt != nil {
			values["sla_resolution_due_at"] = t.SLAResolutionDueAt.Add(paused)
		}
		return model.Update(ctx, t, values)
	}
	return nil
}

// recordFirstResponse: the first public reply from someone other than the requester sets
// first_response_at.
func recordFirstResponse(ctx context.Context, t *Ticket, kind CommentType, author *Actor) error {
	byRequester := author != nil && author.Kind == t.UserType && author.ID == t.UserID
	if t.FirstResponseAt == nil && kind == Reply && !byRequester {
		return model.Update(ctx, t, db.Values{"first_response_at": time.Now()})
	}
	return nil
}

// Breaches are the tickets CheckBreaches found.
type Breaches struct {
	FirstResponse []Ticket
	Resolution    []Ticket
}

// CheckBreaches flags open tickets past their first-response due date (never answered) or
// resolution due date (not paused), once each, dispatching the breach events. dryRun only lists
// them.
func CheckBreaches(ctx context.Context, dryRun bool) (Breaches, error) {
	now := time.Now()
	first, err := Active().WhereNotNull("sla_first_response_due_at").WhereLt("sla_first_response_due_at", now).
		WhereNull("first_response_at").WhereNull("sla_first_response_breached_at").Get(ctx)
	if err != nil {
		return Breaches{}, err
	}
	resolution, err := Active().WhereNotNull("sla_resolution_due_at").WhereLt("sla_resolution_due_at", now).
		WhereNull("sla_paused_at").WhereNull("sla_resolution_breached_at").Get(ctx)
	if err != nil || dryRun {
		return Breaches{FirstResponse: first, Resolution: resolution}, err
	}
	for i := range first {
		if err := model.Update(ctx, &first[i], db.Values{"sla_first_response_breached_at": now}); err != nil {
			return Breaches{}, err
		}
		if err := emit(ctx, SLAFirstResponseBreached{Ticket: first[i]}); err != nil {
			return Breaches{}, err
		}
	}
	for i := range resolution {
		if err := model.Update(ctx, &resolution[i], db.Values{"sla_resolution_breached_at": now}); err != nil {
			return Breaches{}, err
		}
		if err := emit(ctx, SLAResolutionBreached{Ticket: resolution[i]}); err != nil {
			return Breaches{}, err
		}
	}
	return Breaches{FirstResponse: first, Resolution: resolution}, nil
}
