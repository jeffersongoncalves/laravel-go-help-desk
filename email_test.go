package helpdesk_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/crypt"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/eventtest"
	"go.laravel.com/httpclienttest"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/queuetest"
	"go.laravel.com/webtest"

	hd "github.com/jeffersongoncalves/laravel-go-help-desk"
)

const resendKey = "resend-signing-key"

func newMailApp(t *testing.T) *laraveltest.Client {
	t.Helper()
	return laraveltest.New(t, laravel.Options{
		Drivers: []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{hd.New(func(c *hd.Config) {
			c.ResolveRequester = func(_ context.Context, email, _ string) (*hd.Actor, error) {
				if email != "sender@example.com" {
					return nil, nil
				}
				a := hd.NewActor("User", 1).Named("Sender", email)
				return &a, nil
			}
			c.CannedVariables = map[string]hd.CannedVariable{
				"order":     func(context.Context, hd.Ticket, *hd.Actor) (string, error) { return "#42", nil },
				"user_name": func(context.Context, hd.Ticket, *hd.Actor) (string, error) { return "hijacked", nil },
			}
		})},
	}, laraveltest.Env(map[string]string{
		"DATABASE_URL":                       "sqlite::memory:",
		"HELPDESK_MAILGUN_SIGNING_KEY":       "mailgun-key",
		"HELPDESK_POSTMARK_WEBHOOK_USERNAME": "pm",
		"HELPDESK_POSTMARK_WEBHOOK_PASSWORD": "secret",
		"HELPDESK_SENDGRID_WEBHOOK_USERNAME": "sg",
		"HELPDESK_SENDGRID_WEBHOOK_PASSWORD": "secret",
		"HELPDESK_RESEND_WEBHOOK_SECRET":     "whsec_" + base64.StdEncoding.EncodeToString([]byte(resendKey)),
		"HELPDESK_RESEND_API_KEY":            "re_key",
	}), laraveltest.RefreshDatabase)
}

func TestCannedResponsesRenderAndFilterByDepartment(t *testing.T) {
	client := newMailApp(t)
	ctx := client.Context()
	support, err := hd.MakeDepartment(ctx, "Support", "")
	must(t, err)
	sales, err := hd.MakeDepartment(ctx, "Sales", "")
	must(t, err)
	for _, c := range []hd.CannedResponse{
		{Title: "B global", Body: "{ticket_code} for {user_name} by {agent_name} in {department}, order {order}, {unknown}", IsActive: true},
		{Title: "A support", DepartmentID: &support.ID, IsActive: true},
		{Title: "Sales only", DepartmentID: &sales.ID, IsActive: true},
		{Title: "Inactive", IsActive: false},
	} {
		must(t, model.Create(ctx, &c))
	}
	list, err := hd.CannedResponses(&support.ID).Get(ctx)
	must(t, err)
	if len(list) != 2 || list[0].Title != "A support" || list[1].Title != "B global" {
		t.Fatalf("support responses = %+v", list)
	}
	global, err := hd.CannedResponses(nil).Get(ctx)
	must(t, err)
	if len(global) != 1 {
		t.Fatalf("global responses = %+v", global)
	}

	ticket, err := hd.OpenTicket(ctx, ada, hd.NewTicket{DepartmentID: support.ID, Title: "Help", Description: "x"})
	must(t, err)
	got, err := list[1].Render(ctx, ticket, &bob)
	must(t, err)
	want := ticket.ReferenceNumber + " for Ada by Bob in Support, order #42, {unknown}"
	if got != want {
		t.Errorf("render = %q, want %q", got, want)
	}
}

func TestKnowledgeBaseSearch(t *testing.T) {
	client := newMailApp(t)
	ctx := client.Context()
	support, err := hd.MakeDepartment(ctx, "Support", "")
	must(t, err)
	first, err := hd.MakeKbArticle(ctx, hd.KbArticle{Title: "Reset your password", Body: "Use the 100% safe form.", IsPublished: true, DepartmentID: &support.ID})
	must(t, err)
	second, err := hd.MakeKbArticle(ctx, hd.KbArticle{Title: "Reset your password", Body: "Draft", IsPublished: false})
	must(t, err)
	if first.Slug != "reset-your-password" || second.Slug != "reset-your-password-2" {
		t.Errorf("slugs = %q, %q", first.Slug, second.Slug)
	}
	for term, want := range map[string]int{"PASSWORD": 1, "100%": 1, "1_0": 0, "missing": 0} {
		found, err := hd.SearchKnowledgeBase(ctx, term, nil)
		must(t, err)
		if len(found) != want {
			t.Errorf("search %q = %d articles, want %d", term, len(found), want)
		}
	}
	other := support.ID + 1
	found, err := hd.SearchKnowledgeBase(ctx, "password", &other)
	must(t, err)
	if len(found) != 0 {
		t.Errorf("department filter = %+v", found)
	}
	must(t, first.RecordView(ctx))
	must(t, model.Refresh(ctx, &first))
	if first.ViewsCount != 1 {
		t.Errorf("views = %d", first.ViewsCount)
	}
}

// store saves an inbound email and runs its job.
func store(t *testing.T, client *laraveltest.Client, queued *queuetest.Fake, m hd.InboundMessage) hd.InboundEmail {
	t.Helper()
	ctx := client.Context()
	e, created, err := hd.StoreInbound(ctx, "", m)
	must(t, err)
	if !created {
		t.Fatal("email was not created")
	}
	queued.AssertPushed(func(j queuetest.Job[hd.ProcessInboundEmail]) bool { return j.Job.Email.ID == e.ID })
	client.Attempt(hd.ProcessInboundEmail{Email: e}).AssertSucceeded()
	must(t, model.Refresh(ctx, &e))
	return e
}

func TestAnInboundEmailOpensATicketThenReplies(t *testing.T) {
	client := newMailApp(t)
	ctx := client.Context()
	events := eventtest.New(client, eventtest.Only(hd.InboundEmailReceived{}, hd.InboundEmailProcessed{}))
	queued := queuetest.New(client, queuetest.Only(hd.ProcessInboundEmail{}))
	_, err := hd.MakeDepartment(ctx, "Support", "")
	must(t, err)

	e := store(t, client, queued, hd.InboundMessage{MessageID: "<first@example.com>", From: "Sender <sender@example.com>",
		To: []string{"help@acme.com"}, Subject: "I need help", TextBody: "<img src=x onerror=alert(1)>\n\nOn Monday Bob wrote:\n> old"})
	if e.Status != hd.InboundProcessed || e.TicketID == nil || deref(e.FromName) != "Sender" {
		t.Fatalf("email = %+v", e)
	}
	ticket, err := model.Find[hd.Ticket](ctx, *e.TicketID)
	must(t, err)
	if ticket.Title != "I need help" || ticket.Source != "email" || ticket.Description != "&lt;img src=x onerror=alert(1)&gt;" || ticket.UserID != "1" {
		t.Errorf("ticket = %+v", ticket)
	}

	reply := store(t, client, queued, hd.InboundMessage{MessageID: "<second@example.com>", From: "sender@example.com",
		InReplyTo: "<first@example.com>", Subject: "Re: I need help", HTMLBody: "<p>Hi &lt;b&gt;</p><script>x</script>"})
	if reply.Status != hd.InboundProcessed || reply.CommentID == nil || *reply.TicketID != ticket.ID {
		t.Fatalf("reply = %+v", reply)
	}
	comments, err := ticket.Comments(ctx, false)
	must(t, err)
	if len(comments) != 1 || comments[0].Body != "Hi &lt;b&gt;x" {
		t.Errorf("comments = %+v", comments)
	}

	// A reply to the reply threads through the comment's Message-ID; then by the subject.
	third := store(t, client, queued, hd.InboundMessage{From: "sender@example.com", References: "<x@y> <second@example.com>", TextBody: "again"})
	fourth := store(t, client, queued, hd.InboundMessage{From: "sender@example.com", Subject: "About " + ticket.ReferenceNumber, TextBody: "more"})
	if *third.TicketID != ticket.ID || *fourth.TicketID != ticket.ID {
		t.Errorf("threading: %v, %v", *third.TicketID, *fourth.TicketID)
	}
	empty := store(t, client, queued, hd.InboundMessage{From: "sender@example.com", InReplyTo: "<first@example.com>", TextBody: "> only a quote"})
	if empty.Status != hd.InboundIgnored {
		t.Errorf("empty reply status = %s", empty.Status)
	}
	events.AssertDispatchedTimes[hd.InboundEmailReceived](5)
	events.AssertDispatchedTimes[hd.InboundEmailProcessed](4)
}

func TestInboundEmailFailures(t *testing.T) {
	client := newMailApp(t)
	ctx := client.Context()
	queued := queuetest.New(client, queuetest.Only(hd.ProcessInboundEmail{}))

	stranger := store(t, client, queued, hd.InboundMessage{From: "who@example.com", Subject: "Hi", TextBody: "x"})
	if stranger.Status != hd.InboundFailed || deref(stranger.ErrorMessage) != "No user found for email address who@example.com." {
		t.Errorf("stranger = %+v", stranger)
	}
	noDepartment := store(t, client, queued, hd.InboundMessage{From: "sender@example.com", Subject: "Hi", TextBody: "x"})
	if noDepartment.Status != hd.InboundFailed || deref(noDepartment.ErrorMessage) != "No active department found to assign the ticket." {
		t.Errorf("no department = %+v", noDepartment)
	}
	// Not pending: left alone.
	client.Attempt(hd.ProcessInboundEmail{Email: noDepartment}).AssertSucceeded()

	_, created, err := hd.StoreInbound(ctx, "", hd.InboundMessage{MessageID: stranger.MessageID, From: "sender@example.com"})
	must(t, err)
	if created {
		t.Error("a redelivery was stored twice")
	}
}

func TestTheChannelPicksTheDepartment(t *testing.T) {
	client := newMailApp(t)
	ctx := client.Context()
	queued := queuetest.New(client, queuetest.Only(hd.ProcessInboundEmail{}))
	_, err := hd.MakeDepartment(ctx, "Support", "")
	must(t, err)
	billing, err := hd.MakeDepartment(ctx, "Billing", "")
	must(t, err)
	channel := hd.EmailChannel{Name: "Billing", Driver: "postmark", EmailAddress: "billing@acme.com", DepartmentID: &billing.ID,
		Settings: crypt.NewEncrypted(map[string]any{"token": "x"}), IsActive: true}
	must(t, model.Create(ctx, &channel))

	e := store(t, client, queued, hd.InboundMessage{From: "sender@example.com", To: []string{"billing@acme.com"}, Subject: "Invoice", TextBody: "x"})
	if e.EmailChannelID == nil || *e.EmailChannelID != channel.ID {
		t.Fatalf("channel = %v", e.EmailChannelID)
	}
	ticket, err := model.Find[hd.Ticket](ctx, *e.TicketID)
	must(t, err)
	if ticket.DepartmentID != billing.ID {
		t.Errorf("department = %d", ticket.DepartmentID)
	}
	must(t, model.Refresh(ctx, &channel))
	if channel.Settings.Value["token"] != "x" {
		t.Errorf("settings = %v", channel.Settings.Value)
	}
}

func post(client *laraveltest.Client, driver, contentType string, body []byte, edit func(r *http.Request)) *webtest.Response {
	req := httptest.NewRequest("POST", "/help-desk/webhooks/"+driver, bytes.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	if edit != nil {
		edit(req)
	}
	return client.Do(req)
}

func stored(t *testing.T, client *laraveltest.Client) []hd.InboundEmail {
	t.Helper()
	emails, err := model.Query[hd.InboundEmail]().OrderBy("id").Get(client.Context())
	must(t, err)
	return emails
}

func TestPostmarkAndSendGridWebhooksNeedBasicAuth(t *testing.T) {
	client := newMailApp(t)
	queuetest.New(client)
	body, _ := json.Marshal(map[string]any{"MessageID": "pm-1", "FromFull": map[string]string{"Email": "sender@example.com", "Name": "Sender"},
		"ToFull": []map[string]string{{"Email": "help@acme.com"}}, "Subject": "Hi", "TextBody": "Body",
		"Headers": []map[string]string{{"Name": "In-Reply-To", "Value": "<a@b>"}}})
	post(client, "postmark", "application/json", body, nil).AssertForbidden()
	post(client, "postmark", "application/json", body, func(r *http.Request) { r.SetBasicAuth("pm", "wrong") }).AssertForbidden()
	post(client, "postmark", "application/json", body, func(r *http.Request) { r.SetBasicAuth("pm", "secret") }).AssertOK()

	form := url.Values{"headers": {"Message-ID: <sg-1@example.com>\nReferences: <r@x>"}, "from": {"Sender <sender@example.com>"},
		"to": {"help@acme.com"}, "envelope": {`{"to":["help@acme.com"],"from":"sender@example.com"}`}, "subject": {"Sg"}, "text": {"Body"}}
	post(client, "sendgrid", "application/x-www-form-urlencoded", []byte(form.Encode()), func(r *http.Request) { r.SetBasicAuth("pm", "secret") }).AssertForbidden()
	post(client, "sendgrid", "application/x-www-form-urlencoded", []byte(form.Encode()), func(r *http.Request) { r.SetBasicAuth("sg", "secret") }).AssertOK()

	emails := stored(t, client)
	if len(emails) != 2 {
		t.Fatalf("emails = %+v", emails)
	}
	if emails[0].MessageID != "pm-1" || emails[0].FromAddress != "sender@example.com" || deref(emails[0].InReplyTo) != "<a@b>" || emails[0].ToAddresses.V[0] != "help@acme.com" {
		t.Errorf("postmark = %+v", emails[0])
	}
	if emails[1].MessageID != "<sg-1@example.com>" || deref(emails[1].References) != "<r@x>" || emails[1].FromAddress != "sender@example.com" {
		t.Errorf("sendgrid = %+v", emails[1])
	}
}

func TestMailgunWebhookChecksItsSignature(t *testing.T) {
	client := newMailApp(t)
	queuetest.New(client)
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte("mailgun-key"))
	mac.Write([]byte(timestamp + "tok"))
	form := url.Values{"timestamp": {timestamp}, "token": {"tok"}, "signature": {hex.EncodeToString(mac.Sum(nil))},
		"Message-Id": {"<mg-1@example.com>"}, "from": {"Sender <sender@example.com>"}, "recipient": {"help@acme.com"},
		"subject": {"Mg"}, "body-plain": {"Body"}}
	post(client, "mailgun", "application/x-www-form-urlencoded", []byte(form.Encode()), nil).AssertOK()
	form.Set("token", "other")
	post(client, "mailgun", "application/x-www-form-urlencoded", []byte(form.Encode()), nil).AssertForbidden()

	if emails := stored(t, client); len(emails) != 1 || emails[0].MessageID != "<mg-1@example.com>" || deref(emails[0].TextBody) != "Body" {
		t.Errorf("emails = %+v", emails)
	}
}

func TestResendWebhookFetchesTheBody(t *testing.T) {
	client := newMailApp(t)
	queuetest.New(client)
	fake := httpclienttest.New(client).Respond("api.resend.com/*", httpclienttest.JSON(map[string]any{
		"text": "Fetched body", "headers": []map[string]string{{"name": "In-Reply-To", "value": "<orig@x>"}}}))
	sign := func(body []byte) func(r *http.Request) {
		return func(r *http.Request) {
			id, ts := "msg_1", strconv.FormatInt(time.Now().Unix(), 10)
			mac := hmac.New(sha256.New, []byte(resendKey))
			mac.Write([]byte(id + "." + ts + "."))
			mac.Write(body)
			r.Header.Set("Svix-Id", id)
			r.Header.Set("Svix-Timestamp", ts)
			r.Header.Set("Svix-Signature", "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
		}
	}
	other, _ := json.Marshal(map[string]any{"type": "email.sent", "data": map[string]any{}})
	res := post(client, "resend", "application/json", other, sign(other)).AssertOK()
	if !strings.Contains(res.Body, "ignored") {
		t.Errorf("body = %s", res.Body)
	}
	body, _ := json.Marshal(map[string]any{"type": "email.received", "data": map[string]any{"email_id": "em_1",
		"message_id": "<rs-1@example.com>", "from": "sender@example.com", "to": []string{"help@acme.com"}, "subject": "Rs"}})
	post(client, "resend", "application/json", body, nil).AssertForbidden()
	post(client, "resend", "application/json", body, sign(body)).AssertOK()

	fake.AssertSent(func(r *httpclienttest.Request) bool {
		return strings.HasSuffix(r.URL, "/emails/em_1") && r.HasHeader("Authorization", "Bearer re_key")
	})
	if emails := stored(t, client); len(emails) != 1 || deref(emails[0].TextBody) != "Fetched body" || deref(emails[0].InReplyTo) != "<orig@x>" {
		t.Errorf("emails = %+v", emails)
	}
}

func TestCleanInboundEmails(t *testing.T) {
	client := newMailApp(t)
	ctx := client.Context()
	queuetest.New(client)
	for i, status := range []string{hd.InboundProcessed, hd.InboundIgnored, hd.InboundFailed, hd.InboundProcessed} {
		e, _, err := hd.StoreInbound(ctx, "", hd.InboundMessage{From: "sender@example.com"})
		must(t, err)
		created := time.Now().AddDate(0, 0, -40)
		if i == 3 {
			created = time.Now()
		}
		must(t, model.Update(ctx, &e, db.Values{"status": status, "created_at": created}))
	}
	deleted, err := hd.CleanInboundEmails(ctx, 0)
	must(t, err)
	if deleted != 2 || len(stored(t, client)) != 2 {
		t.Errorf("deleted = %d", deleted)
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
