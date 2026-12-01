package notify

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	mrand "math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/store"
)

func newTestNotifier(t *testing.T, opt Options) (*Notifier, *store.Store) {
	t.Helper()
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	n, err := New(context.Background(), st, slog.New(slog.NewTextHandler(io.Discard, nil)), opt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	return n, st
}

func TestWebhookPrefixesMatchWholeHostAndSegments(t *testing.T) {
	n, _ := newTestNotifier(t, Options{WebhookPrefixes: []string{"https://hooks.example.com", "https://api.example.com:8443/hooks/team"}})
	for _, ok := range []string{
		"https://hooks.example.com", "https://hooks.example.com/", "https://HOOKS.example.com/any/path?x=1",
		"https://api.example.com:8443/hooks/team", "https://api.example.com:8443/hooks/team/", "https://api.example.com:8443/hooks/team/abc",
	} {
		if err := n.CheckWebhook(ok); err != nil {
			t.Errorf("%s refused: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"https://hooks.example.com.attacker.example/", // the raw prefix is a string prefix of this host
		"https://hooks.example.com@attacker.example/",
		"https://user@hooks.example.com/",
		"http://hooks.example.com/",
		"https://hooks.example.com:444/",
		"https://api.example.com/hooks/team/abc", // port differs
		"https://api.example.com:8443/hooks/teammate",
		"https://api.example.com:8443/hooks/team/../../admin",
		"https://api.example.com:8443/hooks/team/%2e%2e/admin",
		"https://api.example.com:8443/hooks/team%2F..%2Fadmin",
		"https://api.example.com:8443/hooks",
		"hooks.example.com/x",
	} {
		if err := n.CheckWebhook(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestAmbiguousWebhookPrefixesAreRejected(t *testing.T) {
	for _, p := range []string{"hooks.example.com", "https://", "ftp://hooks.example.com/", "https://hooks.example.com/x?y=1",
		"https://hooks.example.com/#frag", "https://u:p@hooks.example.com/", "https://hooks.example.com/a/../b"} {
		st, _ := store.OpenMemory()
		_, err := New(context.Background(), st, slog.New(slog.NewTextHandler(io.Discard, nil)), Options{WebhookPrefixes: []string{p}})
		st.Close()
		if err == nil {
			t.Errorf("prefix %q accepted", p)
		}
	}
}

func testSubscription(t *testing.T, endpoint string) *store.PushSubscription {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	secret := make([]byte, 16)
	rand.Read(secret)
	return &store.PushSubscription{Endpoint: endpoint, P256dh: base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes()),
		Auth: base64.RawURLEncoding.EncodeToString(secret)}
}

func TestPushDoesNotFollowRedirects(t *testing.T) {
	var elsewhere atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			elsewhere.Add(1)
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	n, _ := newTestNotifier(t, Options{ExtraPushHosts: []string{"127.0.0.1"}})
	n.http.Transport = srv.Client().Transport // trust the test certificate; the redirect policy stays
	res, err := n.push(context.Background(), testSubscription(t, srv.URL+"/push"), []byte(`{}`), Note{})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusTemporaryRedirect || elsewhere.Load() != 0 {
		t.Fatalf("push followed a redirect: status %d, %d hits elsewhere", res.StatusCode, elsewhere.Load())
	}
}

// stallTransport holds every request until its context ends.
type stallTransport struct{ entered chan string }

func (s stallTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	s.entered <- r.URL.Path
	select {
	case <-r.Context().Done():
		return nil, r.Context().Err()
	case <-time.After(5 * time.Second):
		return nil, errors.New("push was not cancelled")
	}
}

// A push still being prepared (DNS, TLS, request) when its login ends is
// cancelled, and only that login's.
func TestRevokingALoginCancelsItsPushesInFlight(t *testing.T) {
	cases := []struct {
		name   string
		revoke func(n *Notifier, userID int64)
	}{
		{"sign-out", func(n *Notifier, id int64) { n.RevokeLogin(id, "phone") }},
		{"password change elsewhere", func(n *Notifier, id int64) { n.RevokeOtherLogins(id, "laptop") }},
		{"user disabled", func(n *Notifier, id int64) { n.Revoke(id) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n, st := newTestNotifier(t, Options{ExtraPushHosts: []string{"push.test"},
				LoginValid: func(context.Context, string) (bool, error) { return true, nil }})
			tr := stallTransport{entered: make(chan string, 1)}
			n.http.Transport = tr
			ctx := context.Background()
			u, _ := st.CreateUser(ctx, "alice", "", "x", store.RoleMember)
			if err := st.CreateLoginSession(ctx, "phone", u.ID, "", ""); err != nil {
				t.Fatal(err)
			}
			s := testSubscription(t, "https://push.test/phone")
			s.UserID, s.LoginHash = u.ID, "phone"
			if _, err := st.SavePushSubscription(ctx, s, 10); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() { n.deliver(ctx, u.ID, 0, Note{Title: "t"}); close(done) }()
			<-tr.entered
			c.revoke(n, u.ID)
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("push in flight was not cancelled")
			}
		})
	}
}

func TestDeliverySkipsEndedLoginsAndRevokedUsers(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	live := map[string]bool{"live": true}
	n, st := newTestNotifier(t, Options{ExtraPushHosts: []string{"127.0.0.1"},
		LoginValid: func(_ context.Context, h string) (bool, error) { return live[h], nil }})
	n.http.Transport = srv.Client().Transport
	ctx := context.Background()
	u, err := st.CreateUser(ctx, "alice", "", "x", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"live", "stale"} {
		if err := st.CreateLoginSession(ctx, h, u.ID, "", ""); err != nil {
			t.Fatal(err)
		}
		s := testSubscription(t, srv.URL+"/"+h)
		s.UserID, s.LoginHash = u.ID, h
		if _, err := st.SavePushSubscription(ctx, s, 10); err != nil {
			t.Fatal(err)
		}
	}
	// The "stale" login still has its row (not yet pruned) but is no longer valid.
	n.deliver(ctx, u.ID, 0, Note{Title: "t"})
	subs, _ := st.PushSubscriptions(ctx, u.ID)
	if hits.Load() != 1 || len(subs) != 1 || subs[0].LoginHash != "live" {
		t.Fatalf("%d pushes sent, %d subscriptions left", hits.Load(), len(subs))
	}
	// A note queued before the user's access ended is dropped.
	n.Revoke(u.ID)
	n.deliver(ctx, u.ID, 0, Note{Title: "t"})
	if hits.Load() != 1 {
		t.Fatal("a note queued before revocation was still sent")
	}
	// Subscriptions need a login that exists.
	s := testSubscription(t, srv.URL+"/x")
	s.UserID, s.LoginHash = u.ID, "missing"
	if _, err := st.SavePushSubscription(ctx, s, 10); err == nil {
		t.Fatal("subscription saved for a login that does not exist")
	}
}

// A user gets at most rateMax alerts a minute (each tag once per minGap);
// a note that replaces an earlier one is never held back.
func TestSendLimitsAlertsPerUser(t *testing.T) {
	n, _ := newTestNotifier(t, Options{})
	ctx := context.Background()
	sent := 0
	for i := 0; i < 15; i++ {
		if n.Send(ctx, 1, Note{Title: "t", Tag: "tag-" + string(rune('a'+i))}) {
			sent++
		}
	}
	if sent != n.rateMax {
		t.Fatalf("%d of 15 sent, want %d", sent, n.rateMax)
	}
	if !n.Send(ctx, 2, Note{Title: "t", Tag: "x"}) {
		t.Fatal("another user's alert was held back")
	}
	if !n.Send(ctx, 1, Note{Title: "t", Tag: "tag-a", Replace: true}) || !n.Send(ctx, 1, Note{Title: "t", Tag: "tag-a", Replace: true}) {
		t.Fatal("a replacement was held back")
	}
	if n.Send(ctx, 2, Note{Title: "t", Tag: "x"}) {
		t.Fatal("the same tag within minGap was sent twice")
	}
	if !n.Send(ctx, 2, Note{Title: "t", Tag: "x", Distinct: true}) {
		t.Fatal("a distinct alert was collapsed")
	}
}

// A user's notes leave in the order they were sent, one at a time (a push
// service keeping the last note of a topic then keeps the newest), and carry
// increasing numbers.
func TestNotesLeaveInOrder(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Title string }
		_ = json.NewDecoder(r.Body).Decode(&b)
		time.Sleep(time.Duration(mrand.Intn(15)) * time.Millisecond) // (answers at their own pace)
		mu.Lock()
		got = append(got, b.Title)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	n, st := newTestNotifier(t, Options{WebhookPrefixes: []string{srv.URL + "/"}})
	n.http.Transport = srv.Client().Transport
	ctx := context.Background()
	u, err := st.CreateUser(ctx, "alice", "", "x", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveUserSettings(ctx, u.ID, `{"webhook":"`+srv.URL+`/hook"}`); err != nil {
		t.Fatal(err)
	}
	var want []string
	for i := 0; i < 8; i++ {
		title := fmt.Sprintf("n%d", i)
		want = append(want, title)
		if !n.Send(ctx, u.ID, Note{Title: title, Tag: title}) {
			t.Fatal("held back")
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		done := len(got) == len(want)
		mu.Unlock()
		if done || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("delivered %v, want %v", got, want)
	}
}

// A webhook that hangs does not hold up the devices: pushes go on in their
// own line.
func TestSlowWebhookDoesNotHoldUpPushes(t *testing.T) {
	var pushes atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/hook") {
			<-release // (hangs)
			return
		}
		pushes.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	defer close(release) // (first: the server waits for the hung request)
	n, st := newTestNotifier(t, Options{ExtraPushHosts: []string{"127.0.0.1"}, WebhookPrefixes: []string{srv.URL + "/hook"},
		LoginValid: func(context.Context, string) (bool, error) { return true, nil }})
	n.http.Transport = srv.Client().Transport
	ctx := context.Background()
	u, _ := st.CreateUser(ctx, "alice", "", "x", store.RoleMember)
	if err := st.CreateLoginSession(ctx, "live", u.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	s := testSubscription(t, srv.URL+"/push")
	s.UserID, s.LoginHash = u.ID, "live"
	if _, err := st.SavePushSubscription(ctx, s, 10); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveUserSettings(ctx, u.ID, `{"webhook":"`+srv.URL+`/hook/a"}`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		n.Send(ctx, u.ID, Note{Title: "t", Tag: fmt.Sprintf("t%d", i)})
	}
	deadline := time.Now().Add(5 * time.Second)
	for pushes.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if pushes.Load() != 3 {
		t.Fatalf("%d of 3 pushes while the webhook hangs", pushes.Load())
	}
}

// A full line lets the oldest plain note go, never a replacement.
func TestFullLineKeepsReplacements(t *testing.T) {
	var l lines
	l.add(1, queued{note: Note{Tag: "r", Replace: true}})
	for i := 0; i < queueMax; i++ {
		l.add(1, queued{note: Note{Tag: fmt.Sprint(i)}})
	}
	line := l[1]
	if len(line) != queueMax || !line[0].note.Replace || line[1].note.Tag != "1" {
		t.Fatalf("line: %d notes, first %+v, second %q", len(line), line[0].note, line[1].note.Tag)
	}
}

// Replacements: the same alert's is replaced; past twice the bound even
// replacements give way.
func TestReplacementLineBounded(t *testing.T) {
	var l lines
	l.add(1, queued{note: Note{Tag: "a", Replace: true, Title: "1"}})
	l.add(1, queued{note: Note{Tag: "a", Replace: true, Title: "2"}})
	if len(l[1]) != 1 || l[1][0].note.Title != "2" {
		t.Fatalf("same alert: %+v", l[1])
	}
	for i := 0; i < 5*queueMax; i++ {
		l.add(1, queued{note: Note{Tag: fmt.Sprint(i), Replace: true}})
	}
	if len(l[1]) > 2*queueMax {
		t.Fatalf("%d replacements waiting", len(l[1]))
	}
}

// Each note says how many agents wait (the app icon's number), none
// included; without a count told, it says nothing.
func TestNotesSayTheBadge(t *testing.T) {
	n, _ := newTestNotifier(t, Options{})
	var note Note
	n.stampBadge(7, &note)
	if b, _ := json.Marshal(note); strings.Contains(string(b), "badge") {
		t.Fatalf("a badge said with no count told: %s", b)
	}
	n.SetBadges(func(u int64) int {
		if u == 7 {
			return 2
		}
		return 0
	})
	for u, want := range map[int64]string{7: `"badge":2,"badge_for":7`, 8: `"badge":0,"badge_for":8`} {
		var note Note
		n.stampBadge(u, &note)
		if b, _ := json.Marshal(note); !strings.Contains(string(b), want) {
			t.Fatalf("user %d: %s, want %s in it", u, b, want)
		}
	}
}

func TestRateLimitSummaryDeliversAllNames(t *testing.T) {
	type hookPayload struct {
		Title string `json:"title"`
		Body  string `json:"body"`
		URL   string `json:"url"`
	}
	var mu sync.Mutex
	var got []hookPayload
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b hookPayload
		_ = json.NewDecoder(r.Body).Decode(&b)
		mu.Lock()
		got = append(got, b)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	n, st := newTestNotifier(t, Options{WebhookPrefixes: []string{srv.URL + "/"}, WebhookChinese: true})
	n.http.Transport = srv.Client().Transport
	n.rateMax = 2
	n.rateWindow = 80 * time.Millisecond

	ctx := context.Background()
	u, err := st.CreateUser(ctx, "alice", "", "x", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveUserSettings(ctx, u.ID, `{"webhook":"`+srv.URL+`/hook"}`); err != nil {
		t.Fatal(err)
	}

	// First 2 pass immediately; next 3 (A, B, C) are rate-limited and held.
	if !n.Send(ctx, u.ID, Note{Title: "Approval needed: X1", TitleZh: "需要批准：X1", Task: "X1", TaskZh: "X1", Tag: "t1", URL: "/agents?s=s1&pane=p1"}) {
		t.Fatal("first note should pass")
	}
	if !n.Send(ctx, u.ID, Note{Title: "Approval needed: X2", TitleZh: "需要批准：X2", Task: "X2", TaskZh: "X2", Tag: "t2", URL: "/agents?s=s1&pane=p2"}) {
		t.Fatal("second note should pass")
	}
	for _, name := range []string{"A", "B", "C"} {
		if n.Send(ctx, u.ID, Note{Title: "Approval needed: " + name, TitleZh: "需要批准：" + name, Task: name, TaskZh: name, Tag: "tag-" + name, URL: "/agents?s=s1&pane=" + name}) {
			t.Fatalf("note %s should have been rate-limited", name)
		}
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		count := len(got)
		mu.Unlock()
		if count >= 3 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 3 {
		t.Fatalf("got %d delivered notes (%+v), want 3 (2 immediate + 1 summary)", len(got), got)
	}
	summary := got[2]
	if summary.Title != "3 个智能体在等你：A、B、C" {
		t.Fatalf("summary title = %q, want %q", summary.Title, "3 个智能体在等你：A、B、C")
	}
	if summary.URL != "/agents?group=needs" {
		t.Fatalf("summary URL = %q, want /agents?group=needs", summary.URL)
	}
}

func TestRateLimitSummaryTruncatesManyNames(t *testing.T) {
	items := make([]heldItem, 0, 8)
	for _, name := range []string{"A", "B", "C", "D", "E", "F", "G", "H"} {
		items = append(items, heldItem{tag: "t-" + name, nameEn: name, nameZh: name})
	}
	note := buildSummaryNote(items)
	if note.Tag != "summary" || note.URL != "/agents?group=needs" {
		t.Fatalf("unexpected summary metadata: tag=%q url=%q", note.Tag, note.URL)
	}
	wantZh := "8 个智能体在等你：A、B、C、D、E 等 8 个"
	if note.TitleZh != wantZh {
		t.Fatalf("TitleZh = %q, want %q", note.TitleZh, wantZh)
	}
	wantEn := "8 agents waiting: A, B, C, D, E and 3 more"
	if note.Title != wantEn {
		t.Fatalf("Title = %q, want %q", note.Title, wantEn)
	}
}

func TestRateLimitSummaryDedupsAndClearsOnReplaceAndRevoke(t *testing.T) {
	type hookPayload struct {
		Title string `json:"title"`
		URL   string `json:"url"`
	}
	var mu sync.Mutex
	var got []hookPayload
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b hookPayload
		_ = json.NewDecoder(r.Body).Decode(&b)
		mu.Lock()
		got = append(got, b)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	n, st := newTestNotifier(t, Options{WebhookPrefixes: []string{srv.URL + "/"}, WebhookChinese: true})
	n.http.Transport = srv.Client().Transport
	n.rateMax = 1
	n.rateWindow = 80 * time.Millisecond

	ctx := context.Background()
	u, _ := st.CreateUser(ctx, "bob", "", "x", store.RoleMember)
	_ = st.SaveUserSettings(ctx, u.ID, `{"webhook":"`+srv.URL+`/hook"}`)

	n.Send(ctx, u.ID, Note{Title: "First", TitleZh: "第一", Task: "First", TaskZh: "第一", Tag: "t0"})
	// Held: Alpha (twice with same tag -> deduped), Beta (then replaced -> removed), Gamma.
	n.Send(ctx, u.ID, Note{Title: "Approval needed: Alpha", TitleZh: "需要批准：Alpha", Task: "Alpha", TaskZh: "Alpha", Tag: "t-a"})
	n.Send(ctx, u.ID, Note{Title: "Approval needed: Alpha", TitleZh: "需要批准：Alpha", Task: "Alpha", TaskZh: "Alpha", Tag: "t-a"})
	n.Send(ctx, u.ID, Note{Title: "Approval needed: Beta", TitleZh: "需要批准：Beta", Task: "Beta", TaskZh: "Beta", Tag: "t-b"})
	n.Send(ctx, u.ID, Note{Title: "Approval needed: Gamma", TitleZh: "需要批准：Gamma", Task: "Gamma", TaskZh: "Gamma", Tag: "t-g"})
	// Beta gets handled before the window ends.
	n.Send(ctx, u.ID, Note{Title: "Handled: Beta", TitleZh: "已处理：Beta", Tag: "t-b", Replace: true, Quiet: true})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		count := len(got)
		mu.Unlock()
		if count >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	if len(got) != 2 {
		mu.Unlock()
		t.Fatalf("got %d webhook notes (%+v), want 2", len(got), got)
	}
	if got[1].Title != "2 个智能体在等你：Alpha、Gamma" {
		title := got[1].Title
		mu.Unlock()
		t.Fatalf("summary title = %q, want %q", title, "2 个智能体在等你：Alpha、Gamma")
	}
	mu.Unlock()

	// Verify Revoke cancels any pending summary.
	u2, _ := st.CreateUser(ctx, "carol", "", "x", store.RoleMember)
	_ = st.SaveUserSettings(ctx, u2.ID, `{"webhook":"`+srv.URL+`/hook"}`)
	n.Send(ctx, u2.ID, Note{Title: "One", Tag: "c0"})
	n.Send(ctx, u2.ID, Note{Title: "Held", Task: "Held", TaskZh: "Held", Tag: "c1"})
	n.Revoke(u2.ID)
	time.Sleep(150 * time.Millisecond)
	n.mu.Lock()
	if _, still := n.held[u2.ID]; still {
		n.mu.Unlock()
		t.Fatal("revoked user still had held summary")
	}
	n.mu.Unlock()
}
