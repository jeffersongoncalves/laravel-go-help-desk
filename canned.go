package helpdesk

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.laravel.com/model"
	"go.laravel.com/str"
)

// CannedResponse is a reply template operators insert into a ticket. DepartmentID nil = every
// department.
type CannedResponse struct {
	ID           int64
	DepartmentID *int64
	Title        string
	Body         string
	IsActive     bool
	SortOrder    int
	CreatedAt    time.Time
	UpdatedAt    time.Time
	DeletedAt    *time.Time
}

func (CannedResponse) TableName() string { return "help_desk_canned_responses" }

// CannedResponses queries the active responses for a department (plus the ones for every
// department), by sort_order then title. departmentID nil = only the ones for every department.
func CannedResponses(departmentID *int64) *model.Builder[CannedResponse] {
	q := model.Query[CannedResponse]().WhereNull("deleted_at").WhereEq("is_active", true)
	if departmentID != nil {
		q = q.WhereGroup(func(q *model.Builder[CannedResponse]) *model.Builder[CannedResponse] {
			return q.WhereNull("department_id").OrWhereEq("department_id", *departmentID)
		})
	} else {
		q = q.WhereNull("department_id")
	}
	return q.OrderBy("sort_order").OrderBy("title")
}

// CannedVariable resolves a custom placeholder of a canned response. agent is nil when nobody acts.
type CannedVariable func(ctx context.Context, t Ticket, agent *Actor) (string, error)

// Render fills the placeholders of the body: {ticket_code}, {user_name}, {agent_name},
// {department}, then Config.CannedVariables. A custom name never overrides a core one; an unknown
// placeholder stays as written.
func (c CannedResponse) Render(ctx context.Context, t Ticket, agent *Actor) (string, error) {
	department, err := model.Find[Department](ctx, t.DepartmentID)
	if err != nil {
		return "", err
	}
	requester := ""
	if t.Metadata != nil {
		snapshot, _ := t.Metadata.V["requester"].(map[string]any)
		requester, _ = snapshot["name"].(string)
	}
	vars := map[string]string{"{ticket_code}": t.ReferenceNumber, "{user_name}": requester, "{department}": department.Name, "{agent_name}": ""}
	if agent != nil {
		vars["{agent_name}"] = agent.Name
	}
	for name, resolve := range settings(ctx).CannedVariables {
		key := "{" + name + "}"
		if _, core := vars[key]; core {
			continue
		}
		value, err := resolve(ctx, t, agent)
		if err != nil {
			return "", err
		}
		vars[key] = value
	}
	pairs := make([]string, 0, 2*len(vars))
	for key, value := range vars {
		pairs = append(pairs, key, value)
	}
	return strings.NewReplacer(pairs...).Replace(c.Body), nil
}

// KbArticle is a knowledge base article. Write it with MakeKbArticle, which sets the slug and the
// app key.
type KbArticle struct {
	ID           int64
	DepartmentID *int64
	CategoryID   *int64
	AppKey       *string
	Title        string
	Slug         string
	Body         string
	IsPublished  bool
	ViewsCount   int
	CreatedAt    time.Time
	UpdatedAt    time.Time
	DeletedAt    *time.Time
}

func (KbArticle) TableName() string { return "help_desk_kb_articles" }

// MakeKbArticle saves a, with a unique slug from its title and Config.AppKey when it has none.
func MakeKbArticle(ctx context.Context, a KbArticle) (KbArticle, error) {
	if a.AppKey == nil {
		a.AppKey = opt(settings(ctx).AppKey)
	}
	base := str.Slug(a.Title)
	a.Slug = base
	for n := 2; ; n++ {
		taken, err := model.Query[KbArticle]().WhereEq("slug", a.Slug).Exists(ctx)
		if err != nil {
			return a, err
		}
		if !taken {
			break
		}
		a.Slug = fmt.Sprintf("%s-%d", base, n)
	}
	return a, model.Create(ctx, &a)
}

// SearchKnowledgeBase returns the published articles whose title or body contains term, case
// insensitive. departmentID nil = every department.
func SearchKnowledgeBase(ctx context.Context, term string, departmentID *int64) ([]KbArticle, error) {
	// '!' escapes LIKE wildcards; LOWER on both sides because LIKE is case sensitive on Postgres.
	like := "%" + strings.ToLower(strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(term)) + "%"
	q := model.Query[KbArticle]().WhereNull("deleted_at").WhereEq("is_published", true)
	if departmentID != nil {
		q = q.WhereEq("department_id", *departmentID)
	}
	return q.WhereGroup(func(q *model.Builder[KbArticle]) *model.Builder[KbArticle] {
		return q.WhereRaw("LOWER(title) LIKE ? ESCAPE '!'", like).OrWhereRaw("LOWER(body) LIKE ? ESCAPE '!'", like)
	}).OrderBy("id").Get(ctx)
}

// RecordView counts one view of the article.
func (a *KbArticle) RecordView(ctx context.Context) error {
	return model.Increment(ctx, a, "views_count", 1)
}
