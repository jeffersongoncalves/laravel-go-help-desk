package helpdesk_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/httpclienttest"
	"go.laravel.com/laraveltest"
	"go.laravel.com/webtest"

	hd "github.com/jeffersongoncalves/laravel-go-help-desk"
)

const portalSecret = "portal-secret"

func newCentral(t *testing.T) *laraveltest.Client {
	t.Helper()
	return laraveltest.New(t, laravel.Options{
		Drivers: []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{hd.New(func(c *hd.Config) {
			c.APIClients = map[string]hd.APIClient{"portal": {Secrets: []string{"new-secret", portalSecret}, ActorTypes: []string{"PortalUser"}}}
			c.APIURL, c.APIAppKey, c.APISecret = "https://desk.example.com/help-desk/api", "portal", portalSecret
		})},
	}, laraveltest.Env(map[string]string{"DATABASE_URL": "sqlite::memory:", "HELPDESK_APP_KEY": "central"}),
		laraveltest.RefreshDatabase, laraveltest.FakeDisk("local"))
}

var nonces int

type signedOpts struct {
	app, secret, nonce string
	at                 time.Time
}

func call(t *testing.T, client *laraveltest.Client, method, path string, payload any, opts ...signedOpts) *webtest.Response {
	t.Helper()
	o := signedOpts{app: "portal", secret: portalSecret, at: time.Now()}
	if len(opts) > 0 {
		o = opts[0]
	}
	if o.nonce == "" {
		nonces++
		o.nonce = strings.Repeat("0", 32-len(strconv.Itoa(nonces))) + strconv.Itoa(nonces)
	}
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		must(t, err)
	}
	req := httptest.NewRequest(method, "/help-desk/api"+path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	ts := strconv.FormatInt(o.at.Unix(), 10)
	req.Header.Set(hd.HeaderApp, o.app)
	req.Header.Set(hd.HeaderTimestamp, ts)
	req.Header.Set(hd.HeaderNonce, o.nonce)
	req.Header.Set(hd.HeaderSignature, hd.Signature(o.secret, o.app, method, req.URL.RequestURI(), ts, o.nonce, body))
	return client.Do(req)
}

var portalUser = map[string]any{"type": "PortalUser", "id": "9", "name": "Pat", "email": "pat@portal.test"}

func decodeData[T any](t *testing.T, res *webtest.Response) T {
	t.Helper()
	var e struct{ Data T }
	must(t, json.Unmarshal([]byte(res.Body), &e))
	return e.Data
}

func TestTheSignedAPIServesTheCallingAppsTickets(t *testing.T) {
	client := newCentral(t)
	ctx := client.Context()
	support, err := hd.MakeDepartment(ctx, "Support", "")
	must(t, err)
	_, err = hd.MakeCategory(ctx, support.ID, "Billing", nil)
	must(t, err)

	created := decodeData[hd.RemoteTicket](t, call(t, client, "POST", "/tickets", map[string]any{"department_id": support.ID,
		"title": "Printer", "description": "Jammed", "priority": "high", "actor": portalUser}).AssertCreated())
	if created.Priority != "high" || deref(created.RequesterName) != "Pat" || created.ReferenceNumber == "" {
		t.Fatalf("created = %+v", created)
	}
	ticket, err := hd.FindByUUID(ctx, created.UUID)
	must(t, err)
	if deref(ticket.AppKey) != "portal" || ticket.UserType != "PortalUser" || ticket.UserID != "9" {
		t.Errorf("stored = %+v", ticket)
	}

	call(t, client, "GET", "/tickets/"+created.UUID, nil).AssertOK()
	call(t, client, "GET", "/tickets/by-reference?reference="+created.ReferenceNumber, nil).AssertOK()
	other, err := hd.OpenTicket(ctx, ada, hd.NewTicket{DepartmentID: support.ID, Title: "Central", Description: "x"})
	must(t, err)
	call(t, client, "GET", "/tickets/"+other.UUID, nil).AssertNotFound()
	call(t, client, "GET", "/tickets/by-reference?reference="+other.ReferenceNumber, nil).AssertNotFound()

	list := call(t, client, "GET", "/tickets?"+url.Values{"actor[type]": {"PortalUser"}, "actor[id]": {"9"}}.Encode(), nil).AssertOK()
	if tickets := decodeData[[]hd.RemoteTicket](t, list); len(tickets) != 1 || tickets[0].UUID != created.UUID {
		t.Errorf("list = %s", list.Body)
	}

	updated := decodeData[hd.RemoteTicket](t, call(t, client, "PATCH", "/tickets/"+created.UUID,
		map[string]any{"title": "Printer on fire", "priority": "urgent", "actor": portalUser}).AssertOK())
	if updated.Title != "Printer on fire" || updated.Priority != "urgent" {
		t.Errorf("updated = %+v", updated)
	}
	call(t, client, "POST", "/tickets/"+created.UUID+"/comments", map[string]any{"body": "Any news?", "actor": portalUser}).AssertCreated()
	call(t, client, "POST", "/tickets/"+created.UUID+"/status", map[string]any{"status": "in_progress", "actor": portalUser}).AssertUnprocessable()
	closed := decodeData[hd.RemoteTicket](t, call(t, client, "POST", "/tickets/"+created.UUID+"/status", map[string]any{"status": "closed", "actor": portalUser}).AssertOK())
	if closed.Status != "closed" {
		t.Errorf("status = %s", closed.Status)
	}

	file := decodeData[hd.RemoteAttachment](t, call(t, client, "POST", "/tickets/"+created.UUID+"/attachments",
		map[string]any{"file_name": "log.txt", "mime_type": "text/plain", "contents": base64.StdEncoding.EncodeToString([]byte("hello")), "actor": portalUser}).AssertCreated())
	files := decodeData[[]hd.RemoteAttachment](t, call(t, client, "GET", "/tickets/"+created.UUID+"/attachments", nil).AssertOK())
	got := decodeData[hd.RemoteAttachment](t, call(t, client, "GET", "/tickets/"+created.UUID+"/attachments/"+file.UUID, nil).AssertOK())
	if len(files) != 1 || files[0].Contents != nil || string(got.Contents) != "hello" {
		t.Errorf("files = %+v, download = %q", files, got.Contents)
	}

	departments := decodeData[[]hd.RemoteOption](t, call(t, client, "GET", "/departments", nil).AssertOK())
	categories := decodeData[[]hd.RemoteOption](t, call(t, client, "GET", "/departments/"+strconv.FormatInt(support.ID, 10)+"/categories", nil).AssertOK())
	if len(departments) != 1 || len(categories) != 1 || categories[0].Name != "Billing" {
		t.Errorf("taxonomy = %+v %+v", departments, categories)
	}
}

func TestTheSignedAPIRejectsBadRequests(t *testing.T) {
	client := newCentral(t)
	call(t, client, "GET", "/departments", nil, signedOpts{app: "portal", secret: "wrong", at: time.Now()}).AssertUnauthorized()
	call(t, client, "GET", "/departments", nil, signedOpts{app: "nobody", secret: portalSecret, at: time.Now()}).AssertUnauthorized()
	call(t, client, "GET", "/departments", nil, signedOpts{app: "portal", secret: portalSecret, at: time.Now().Add(-10 * time.Minute)}).AssertUnauthorized()
	// The rotated (new) secret works too; a nonce is accepted once.
	replay := signedOpts{app: "portal", secret: "new-secret", nonce: strings.Repeat("ab", 16), at: time.Now()}
	call(t, client, "GET", "/departments", nil, replay).AssertOK()
	call(t, client, "GET", "/departments", nil, replay).AssertUnauthorized()

	intruder := map[string]any{"type": "Admin", "id": "1"}
	call(t, client, "POST", "/tickets", map[string]any{"department_id": 1, "title": "x", "description": "y", "actor": intruder}).AssertUnprocessable()
}

func TestTheRemoteClientSignsItsRequests(t *testing.T) {
	client := newCentral(t)
	ctx := client.Context()
	fake := httpclienttest.New(client).
		Respond("desk.example.com/help-desk/api/tickets/missing", httpclienttest.JSON(map[string]string{"message": "Ticket not found."}).WithStatus(404)).
		Respond("desk.example.com/*", httpclienttest.JSON(map[string]any{"data": map[string]any{"uuid": "u-1", "status": "open"}}))
	remote := hd.RemoteFrom(ctx)

	ticket, err := remote.OpenTicket(ctx, hd.NewActor("PortalUser", 9).Named("Pat", ""), hd.NewRemoteTicket{DepartmentID: 1, Title: "x", Description: "y"})
	must(t, err)
	if ticket.UUID != "u-1" {
		t.Errorf("ticket = %+v", ticket)
	}
	fake.AssertSent(func(r *httpclienttest.Request) bool {
		u, _ := url.Parse(r.URL)
		want := hd.Signature(portalSecret, "portal", "POST", u.RequestURI(), r.Header.Get(hd.HeaderTimestamp), r.Header.Get(hd.HeaderNonce), r.Body)
		return r.Method == "POST" && u.Path == "/help-desk/api/tickets" && r.Header.Get(hd.HeaderSignature) == want &&
			strings.Contains(string(r.Body), `"actor":{"type":"PortalUser","id":"9","name":"Pat"}`)
	})

	_, err = remote.Ticket(ctx, "missing")
	var apiErr *hd.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 404 {
		t.Errorf("err = %v", err)
	}
	if _, err := remote.ChangeStatus(ctx, hd.NewActor("PortalUser", 9), "u-1", hd.InProgress); err == nil {
		t.Error("in_progress was sent")
	}
	fake.AssertSentCount(2)
}
