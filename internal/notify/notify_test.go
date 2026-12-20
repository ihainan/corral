package notify

import (
	"bytes"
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
	"os"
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
	gotPrefixes := n.WebhookPrefixes()
	wantPrefixes := []string{"https://hooks.example.com/", "https://api.example.com:8443/hooks/team/"}
	if len(gotPrefixes) != len(wantPrefixes) || gotPrefixes[0] != wantPrefixes[0] || gotPrefixes[1] != wantPrefixes[1] {
		t.Fatalf("WebhookPrefixes() = %v, want %v", gotPrefixes, wantPrefixes)
	}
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

func TestWebhookPrefixSharedCases(t *testing.T) {
	raw, err := os.ReadFile("testdata/webhook_prefix_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name     string   `json:"name"`
		Prefixes []string `json:"prefixes"`
		URL      string   `json:"url"`
		Allowed  bool     `json:"allowed"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("shared webhook prefix cases must not be empty")
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			n, _ := newTestNotifier(t, Options{WebhookPrefixes: tc.Prefixes})
			err := n.CheckWebhook(tc.URL)
			got := err == nil
			if got != tc.Allowed {
				t.Fatalf("CheckWebhook(%q) with %v => allowed=%v (err=%v), want %v", tc.URL, tc.Prefixes, got, err, tc.Allowed)
			}
		})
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
	if !n.Send(ctx, 1, Note{Title: "t", Tag: "tag-a", Replace: true}) {
		t.Fatal("a replacement was held back")
	}
	if !n.Send(ctx, 1, Note{Title: "t", Tag: "tag-a", Replace: true}) {
		t.Fatal("a repeated replacement was held back")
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

	// First 2 pass immediately; next 3 (A needs, B failed, C needs) are held.
	if out := n.SendWithOutcome(ctx, u.ID, Note{Title: "Approval needed: X1", TitleZh: "需要批准：X1", Task: "X1", TaskZh: "X1", SummaryKind: SummaryNeeds, Tag: "t1", URL: "/agents?s=s1&pane=p1"}); out != SendSent {
		t.Fatalf("first note outcome = %v, want SendSent", out)
	}
	if out := n.SendWithOutcome(ctx, u.ID, Note{Title: "Approval needed: X2", TitleZh: "需要批准：X2", Task: "X2", TaskZh: "X2", SummaryKind: SummaryNeeds, Tag: "t2", URL: "/agents?s=s1&pane=p2"}); out != SendSent {
		t.Fatalf("second note outcome = %v, want SendSent", out)
	}
	for _, item := range []struct {
		name string
		kind SummaryKind
	}{
		{"A", SummaryNeeds},
		{"B", SummaryFailed},
		{"C", SummaryNeeds},
	} {
		out := n.SendWithOutcome(ctx, u.ID, Note{
			Title: "Approval needed: " + item.name, TitleZh: "需要批准：" + item.name,
			Task: item.name, TaskZh: item.name, SummaryKind: item.kind,
			Tag: "tag-" + item.name, URL: "/agents?s=s1&pane=" + item.name,
		})
		if out != SendHeld {
			t.Fatalf("note %s outcome = %v, want SendHeld", item.name, out)
		}
	}
	// Low-priority done / terminal alerts (SummaryNone) are dropped, NOT held.
	if out := n.SendWithOutcome(ctx, u.ID, Note{Title: "Done: D", TitleZh: "已完成：D", Task: "D", TaskZh: "D", Tag: "tag-D", Quiet: true}); out != SendDropped {
		t.Fatalf("done note outcome = %v, want SendDropped", out)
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
	if summary.Title != "3 个智能体需要你：A、B（出错停止）、C" {
		t.Fatalf("summary title = %q, want %q", summary.Title, "3 个智能体需要你：A、B（出错停止）、C")
	}
	if summary.URL != "/agents?group=needs" {
		t.Fatalf("summary URL = %q, want /agents?group=needs", summary.URL)
	}
}

func TestRateLimitSummaryTruncatesManyNamesAndDedupsDisplayNames(t *testing.T) {
	items := make([]SummaryItem, 0, 8)
	for _, name := range []string{"A", "B", "C", "D", "E", "F", "G", "H"} {
		items = append(items, SummaryItem{Tag: "t-" + name, NameEn: name, NameZh: name, Kind: SummaryNeeds})
	}
	note := buildSummaryNote(items)
	if note.Tag != "summary" || note.URL != "/agents?group=needs" {
		t.Fatalf("unexpected summary metadata: tag=%q url=%q", note.Tag, note.URL)
	}
	wantZh := "8 个智能体需要你：A、B、C、D、E 等 8 个"
	if note.TitleZh != wantZh {
		t.Fatalf("TitleZh = %q, want %q", note.TitleZh, wantZh)
	}
	wantEn := "8 agents need you: A, B, C, D, E and 3 more"
	if note.Title != wantEn {
		t.Fatalf("Title = %q, want %q", note.Title, wantEn)
	}

	// Mixed needs + failed bilingual formatting.
	mixed := buildSummaryNote([]SummaryItem{
		{Tag: "t1", NameEn: "A", NameZh: "A", Kind: SummaryNeeds},
		{Tag: "t2", NameEn: "B", NameZh: "B", Kind: SummaryFailed},
		{Tag: "t3", NameEn: "C", NameZh: "C", Kind: SummaryNeeds},
	})
	if mixed.TitleZh != "3 个智能体需要你：A、B（出错停止）、C" || mixed.Title != "3 agents need you: A, B (error), C" {
		t.Fatalf("mixed summary = (%q, %q)", mixed.TitleZh, mixed.Title)
	}

	// All-failed formatting.
	failedOnly := buildSummaryNote([]SummaryItem{
		{Tag: "f1", NameEn: "Alpha", NameZh: "Alpha", Kind: SummaryFailed},
		{Tag: "f2", NameEn: "Beta", NameZh: "Beta", Kind: SummaryFailed},
	})
	if failedOnly.TitleZh != "2 个智能体出错停止：Alpha、Beta" || failedOnly.Title != "2 agents stopped with an error: Alpha, Beta" {
		t.Fatalf("failed-only summary = (%q, %q)", failedOnly.TitleZh, failedOnly.Title)
	}

	// Same display name across different panes is deduplicated and does not consume slots.
	dupNames := buildSummaryNote([]SummaryItem{
		{Tag: "p1", NameEn: "Proj", NameZh: "Proj", Kind: SummaryNeeds},
		{Tag: "p2", NameEn: "Proj", NameZh: "Proj", Kind: SummaryNeeds},
		{Tag: "p3", NameEn: "Proj", NameZh: "Proj", Kind: SummaryNeeds},
		{Tag: "p4", NameEn: "Other", NameZh: "Other", Kind: SummaryNeeds},
	})
	if dupNames.TitleZh != "4 个智能体需要你：Proj、Other" || dupNames.Title != "4 agents need you: Proj, Other" {
		t.Fatalf("deduped summary = (%q, %q)", dupNames.TitleZh, dupNames.Title)
	}
	sixWithDup := buildSummaryNote([]SummaryItem{
		{Tag: "p1", NameEn: "A", NameZh: "A", Kind: SummaryNeeds},
		{Tag: "p2", NameEn: "A", NameZh: "A", Kind: SummaryNeeds},
		{Tag: "p3", NameEn: "B", NameZh: "B", Kind: SummaryNeeds},
		{Tag: "p4", NameEn: "C", NameZh: "C", Kind: SummaryNeeds},
		{Tag: "p5", NameEn: "D", NameZh: "D", Kind: SummaryNeeds},
		{Tag: "p6", NameEn: "E", NameZh: "E", Kind: SummaryNeeds},
	})
	if strings.Contains(sixWithDup.TitleZh, "等") || sixWithDup.TitleZh != "6 个智能体需要你：A、B、C、D、E" {
		t.Fatalf("duplicate name consumed display slot: %q", sixWithDup.TitleZh)
	}

	// Same display name with both SummaryNeeds and SummaryFailed merges into a
	// single entry whose kind is SummaryFailed (regardless of order), without
	// consuming two display slots.
	sameNameBothKinds := buildSummaryNote([]SummaryItem{
		{Tag: "p1", NameEn: "A", NameZh: "A", Kind: SummaryNeeds},
		{Tag: "p2", NameEn: "A", NameZh: "A", Kind: SummaryFailed},
		{Tag: "p3", NameEn: "B", NameZh: "B", Kind: SummaryNeeds},
	})
	if sameNameBothKinds.TitleZh != "3 个智能体需要你：A（出错停止）、B" || sameNameBothKinds.Title != "3 agents need you: A (error), B" {
		t.Fatalf("same-name mixed kinds = (%q, %q)", sameNameBothKinds.TitleZh, sameNameBothKinds.Title)
	}
	sameNameRevOrder := buildSummaryNote([]SummaryItem{
		{Tag: "p1", NameEn: "A", NameZh: "A", Kind: SummaryFailed},
		{Tag: "p2", NameEn: "A", NameZh: "A", Kind: SummaryNeeds},
		{Tag: "p3", NameEn: "B", NameZh: "B", Kind: SummaryNeeds},
	})
	if sameNameRevOrder.TitleZh != "3 个智能体需要你：A（出错停止）、B" || sameNameRevOrder.Title != "3 agents need you: A (error), B" {
		t.Fatalf("same-name reverse order = (%q, %q)", sameNameRevOrder.TitleZh, sameNameRevOrder.Title)
	}
	sixWithSameNameBothKinds := buildSummaryNote([]SummaryItem{
		{Tag: "p1", NameEn: "A", NameZh: "A", Kind: SummaryNeeds},
		{Tag: "p2", NameEn: "A", NameZh: "A", Kind: SummaryFailed},
		{Tag: "p3", NameEn: "B", NameZh: "B", Kind: SummaryNeeds},
		{Tag: "p4", NameEn: "C", NameZh: "C", Kind: SummaryNeeds},
		{Tag: "p5", NameEn: "D", NameZh: "D", Kind: SummaryNeeds},
		{Tag: "p6", NameEn: "E", NameZh: "E", Kind: SummaryNeeds},
	})
	if strings.Contains(sixWithSameNameBothKinds.TitleZh, "等") || sixWithSameNameBothKinds.TitleZh != "6 个智能体需要你：A（出错停止）、B、C、D、E" {
		t.Fatalf("same-name mixed kinds consumed two slots: %q", sixWithSameNameBothKinds.TitleZh)
	}
}

func TestRateLimitSummaryDropsSilentOnlyAndReappliesFilter(t *testing.T) {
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
	n.rateWindow = 70 * time.Millisecond

	ctx := context.Background()
	u, _ := st.CreateUser(ctx, "silent-user", "", "x", store.RoleMember)
	_ = st.SaveUserSettings(ctx, u.ID, `{"webhook":"`+srv.URL+`/hook"}`)

	// Only SummaryNone (done / terminal) alerts exceed rate limit -> NO summary sent.
	n.SendWithOutcome(ctx, u.ID, Note{Title: "First", TitleZh: "第一", Tag: "s0"})
	if out := n.SendWithOutcome(ctx, u.ID, Note{Title: "Done: X", TitleZh: "已完成：X", Task: "X", TaskZh: "X", Tag: "s1", Quiet: true}); out != SendDropped {
		t.Fatalf("done overflow outcome = %v, want SendDropped", out)
	}
	if out := n.SendWithOutcome(ctx, u.ID, Note{Title: "Terminal alert: T", TitleZh: "终端提醒：T", Task: "T", TaskZh: "T", Tag: "s2"}); out != SendDropped {
		t.Fatalf("terminal overflow outcome = %v, want SendDropped", out)
	}
	time.Sleep(130 * time.Millisecond)
	mu.Lock()
	if len(got) != 1 {
		mu.Unlock()
		t.Fatalf("silent/non-summary overflow sent summary: got %+v, want only 1 initial note", got)
	}
	got = nil
	mu.Unlock()

	// Filter callback disables all held items during the window -> NO summary sent.
	var allowAll atomic.Bool
	allowAll.Store(true)
	n.SetSummaryFilter(func(_ int64, item SummaryItem) bool {
		return allowAll.Load() && !item.Subagent
	})
	n.SendWithOutcome(ctx, u.ID, Note{Title: "Window2", TitleZh: "窗口2", Tag: "w2-0"})
	if out := n.SendWithOutcome(ctx, u.ID, Note{Title: "Need: Sub", TitleZh: "子智能体需要批准：Sub", Task: "Sub", TaskZh: "Sub", SummaryKind: SummaryNeeds, Subagent: true, Tag: "w2-sub"}); out != SendHeld {
		t.Fatalf("subagent note outcome = %v, want SendHeld", out)
	}
	if out := n.SendWithOutcome(ctx, u.ID, Note{Title: "Need: Top", TitleZh: "需要批准：Top", Task: "Top", TaskZh: "Top", SummaryKind: SummaryNeeds, Tag: "w2-top"}); out != SendHeld {
		t.Fatalf("top note outcome = %v, want SendHeld", out)
	}
	// Disable needs before window ends -> everything filtered out.
	allowAll.Store(false)
	time.Sleep(130 * time.Millisecond)
	mu.Lock()
	if len(got) != 1 {
		mu.Unlock()
		t.Fatalf("filtered-out summary still delivered: got %+v, want only 1 initial note", got)
	}
	mu.Unlock()
}

func TestRateLimitSummaryOldTimerDoesNotFlushNewSummary(t *testing.T) {
	n, _ := newTestNotifier(t, Options{})
	ctx := context.Background()
	n.rateMax = 1
	n.rateWindow = time.Hour // keep real timers from firing during the test

	// Fill window and create held summary #1.
	n.SendWithOutcome(ctx, 42, Note{Title: "First", Tag: "t0"})
	if out := n.SendWithOutcome(ctx, 42, Note{Title: "Need: Old", Task: "Old", TaskZh: "Old", SummaryKind: SummaryNeeds, Tag: "t-old"}); out != SendHeld {
		t.Fatalf("old held outcome = %v, want SendHeld", out)
	}
	n.mu.Lock()
	oldSummary := n.held[42]
	n.mu.Unlock()
	if oldSummary == nil {
		t.Fatal("expected oldSummary")
	}

	// Clear summary #1 via Replace, then create brand-new summary #2.
	n.SendWithOutcome(ctx, 42, Note{Title: "Handled: Old", Tag: "t-old", Replace: true, Quiet: true})
	if out := n.SendWithOutcome(ctx, 42, Note{Title: "Need: New", Task: "New", TaskZh: "New", SummaryKind: SummaryNeeds, Tag: "t-new"}); out != SendHeld {
		t.Fatalf("new held outcome = %v, want SendHeld", out)
	}
	n.mu.Lock()
	newSummary := n.held[42]
	n.mu.Unlock()
	if newSummary == nil || newSummary == oldSummary || newSummary.id == oldSummary.id {
		t.Fatalf("expected distinct newSummary instance: old=%+v new=%+v", oldSummary, newSummary)
	}

	// Simulate the stale timer callback for oldSummary running now.
	n.flushHeld(42, oldSummary)

	n.mu.Lock()
	defer n.mu.Unlock()
	if n.held[42] != newSummary || len(n.held[42].items) != 1 || n.held[42].items[0].Tag != "t-new" {
		t.Fatalf("old timer flushed or corrupted newSummary: held=%+v", n.held[42])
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

	n.SendWithOutcome(ctx, u.ID, Note{Title: "First", TitleZh: "第一", Task: "First", TaskZh: "第一", SummaryKind: SummaryNeeds, Tag: "t0"})
	// Held: Alpha (twice with same tag -> deduped), Beta (then replaced -> removed), Gamma.
	n.SendWithOutcome(ctx, u.ID, Note{Title: "Approval needed: Alpha", TitleZh: "需要批准：Alpha", Task: "Alpha", TaskZh: "Alpha", SummaryKind: SummaryNeeds, Tag: "t-a"})
	n.SendWithOutcome(ctx, u.ID, Note{Title: "Approval needed: Alpha", TitleZh: "需要批准：Alpha", Task: "Alpha", TaskZh: "Alpha", SummaryKind: SummaryNeeds, Tag: "t-a"})
	n.SendWithOutcome(ctx, u.ID, Note{Title: "Approval needed: Beta", TitleZh: "需要批准：Beta", Task: "Beta", TaskZh: "Beta", SummaryKind: SummaryNeeds, Tag: "t-b"})
	n.SendWithOutcome(ctx, u.ID, Note{Title: "Approval needed: Gamma", TitleZh: "需要批准：Gamma", Task: "Gamma", TaskZh: "Gamma", SummaryKind: SummaryNeeds, Tag: "t-g"})
	// Beta gets handled before the window ends.
	n.SendWithOutcome(ctx, u.ID, Note{Title: "Handled: Beta", TitleZh: "已处理：Beta", Tag: "t-b", Replace: true, Quiet: true})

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
	if got[1].Title != "2 个智能体需要你：Alpha、Gamma" {
		title := got[1].Title
		mu.Unlock()
		t.Fatalf("summary title = %q, want %q", title, "2 个智能体需要你：Alpha、Gamma")
	}
	mu.Unlock()

	// Verify Revoke cancels any pending summary.
	u2, _ := st.CreateUser(ctx, "carol", "", "x", store.RoleMember)
	_ = st.SaveUserSettings(ctx, u2.ID, `{"webhook":"`+srv.URL+`/hook"}`)
	n.SendWithOutcome(ctx, u2.ID, Note{Title: "One", SummaryKind: SummaryNeeds, Tag: "c0"})
	n.SendWithOutcome(ctx, u2.ID, Note{Title: "Held", Task: "Held", TaskZh: "Held", SummaryKind: SummaryNeeds, Tag: "c1"})
	n.Revoke(u2.ID)
	time.Sleep(150 * time.Millisecond)
	n.mu.Lock()
	if _, still := n.held[u2.ID]; still {
		n.mu.Unlock()
		t.Fatal("revoked user still had held summary")
	}
	n.mu.Unlock()
}

// Fix2 #3: flushHeld keeps items in n.held[userID] while running summaryFilter
// outside n.mu; a concurrent replacement removes its item from h.items without
// pushing a phantom "Handled" notification to devices, and the flushed summary
// omits that item (or is skipped entirely when nothing remains).
func TestFlushHeldConcurrentReplaceRemovesItemWithoutPushingHandled(t *testing.T) {
	type hookPayload struct {
		Title string `json:"title"`
		URL   string `json:"url"`
	}
	var mu sync.Mutex
	var hooks []hookPayload
	var pushes atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/hook") {
			var b hookPayload
			_ = json.NewDecoder(r.Body).Decode(&b)
			mu.Lock()
			hooks = append(hooks, b)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		pushes.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	n, st := newTestNotifier(t, Options{
		ExtraPushHosts:  []string{"127.0.0.1"},
		WebhookPrefixes: []string{srv.URL + "/hook"},
		WebhookChinese:  true,
		LoginValid:      func(context.Context, string) (bool, error) { return true, nil },
	})
	n.http.Transport = srv.Client().Transport
	n.rateMax = 1
	n.rateWindow = 60 * time.Millisecond

	ctx := context.Background()
	u, err := st.CreateUser(ctx, "flush-race", "", "x", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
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

	// Part A: two held items (A, B); B is replaced while summaryFilter runs ->
	// no "Handled" pushed, summary contains only A.
	filterEntered := make(chan struct{})
	filterRelease := make(chan struct{})
	var enteredOnce sync.Once
	n.SetSummaryFilter(func(_ int64, item SummaryItem) bool {
		if item.Tag == "t-b" {
			enteredOnce.Do(func() { close(filterEntered) })
			<-filterRelease
		}
		return true
	})

	if out := n.SendWithOutcome(ctx, u.ID, Note{Title: "Init", TitleZh: "初始", SummaryKind: SummaryNeeds, Tag: "t0"}); out != SendSent {
		t.Fatalf("t0 outcome = %v, want SendSent", out)
	}
	if out := n.SendWithOutcome(ctx, u.ID, Note{Title: "Need: A", TitleZh: "需要批准：A", Task: "A", TaskZh: "A", SummaryKind: SummaryNeeds, Tag: "t-a"}); out != SendHeld {
		t.Fatalf("t-a outcome = %v, want SendHeld", out)
	}
	if out := n.SendWithOutcome(ctx, u.ID, Note{Title: "Need: B", TitleZh: "需要批准：B", Task: "B", TaskZh: "B", SummaryKind: SummaryNeeds, Tag: "t-b"}); out != SendHeld {
		t.Fatalf("t-b outcome = %v, want SendHeld", out)
	}

	select {
	case <-filterEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("flushHeld did not enter summaryFilter in time")
	}

	// Replace B while flushHeld is outside n.mu running summaryFilter.
	if out := n.SendWithOutcome(ctx, u.ID, Note{Title: "Handled: B", TitleZh: "已处理：B", Tag: "t-b", Replace: true, Quiet: true}); out != SendDropped {
		t.Fatalf("replace during flushHeld filter outcome = %v, want SendDropped", out)
	}
	close(filterRelease)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		c := len(hooks)
		mu.Unlock()
		if c >= 2 && pushes.Load() >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	time.Sleep(60 * time.Millisecond)
	mu.Lock()
	if len(hooks) != 2 {
		t.Fatalf("hooks = %+v, want 2 (initial + summary)", hooks)
	}
	if hooks[1].Title != "1 个智能体需要你：A" {
		t.Fatalf("summary title = %q, want %q", hooks[1].Title, "1 个智能体需要你：A")
	}
	mu.Unlock()
	if p := pushes.Load(); p != 2 {
		t.Fatalf("device pushes = %d, want 2 (no phantom Handled push)", p)
	}

	// Part B: single held item removed during summaryFilter -> neither summary
	// nor "Handled" is pushed.
	time.Sleep(80 * time.Millisecond) // expire previous rate window
	mu.Lock()
	hooks = nil
	mu.Unlock()
	pushes.Store(0)

	entered2 := make(chan struct{})
	release2 := make(chan struct{})
	var once2 sync.Once
	n.SetSummaryFilter(func(_ int64, item SummaryItem) bool {
		if item.Tag == "t-only" {
			once2.Do(func() { close(entered2) })
			<-release2
		}
		return true
	})
	if out := n.SendWithOutcome(ctx, u.ID, Note{Title: "Init2", TitleZh: "初始2", SummaryKind: SummaryNeeds, Tag: "t0-2"}); out != SendSent {
		t.Fatalf("t0-2 outcome = %v, want SendSent", out)
	}
	if out := n.SendWithOutcome(ctx, u.ID, Note{Title: "Need: Only", TitleZh: "需要批准：Only", Task: "Only", TaskZh: "Only", SummaryKind: SummaryNeeds, Tag: "t-only"}); out != SendHeld {
		t.Fatalf("t-only outcome = %v, want SendHeld", out)
	}
	select {
	case <-entered2:
	case <-time.After(2 * time.Second):
		t.Fatal("second flushHeld did not enter summaryFilter in time")
	}
	if out := n.SendWithOutcome(ctx, u.ID, Note{Title: "Handled: Only", TitleZh: "已处理：Only", Tag: "t-only", Replace: true, Quiet: true}); out != SendDropped {
		t.Fatalf("replace single item during filter outcome = %v, want SendDropped", out)
	}
	close(release2)

	time.Sleep(120 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(hooks) != 1 {
		t.Fatalf("hooks after removing sole held item during filter = %+v, want 1 (init only)", hooks)
	}
	if p := pushes.Load(); p != 1 {
		t.Fatalf("device pushes after removing sole held item = %d, want 1 (init only)", p)
	}
}

// Fix2 #4: When a tag is still held in the pending summary and a replacement
// arrives with SummaryFailed, it upgrades the held item in place (returns
// SendHeld without pushing separately) so the summary carries the error and
// both devices and webhook receive it. A replacement for an already-sent tag
// still goes through the normal replacement path (SendSent).
func TestHeldItemUpgradedToFailedShipsInSummaryAndWebhook(t *testing.T) {
	type hookPayload struct {
		Title string `json:"title"`
		URL   string `json:"url"`
	}
	var mu sync.Mutex
	var hooks []hookPayload
	var pushes atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/hook") {
			var b hookPayload
			_ = json.NewDecoder(r.Body).Decode(&b)
			mu.Lock()
			hooks = append(hooks, b)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		pushes.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	n, st := newTestNotifier(t, Options{
		ExtraPushHosts:  []string{"127.0.0.1"},
		WebhookPrefixes: []string{srv.URL + "/hook"},
		WebhookChinese:  true,
		LoginValid:      func(context.Context, string) (bool, error) { return true, nil },
	})
	n.http.Transport = srv.Client().Transport
	n.rateMax = 1
	n.rateWindow = 100 * time.Millisecond

	ctx := context.Background()
	u, err := st.CreateUser(ctx, "upgrade-fail", "", "x", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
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

	if out := n.SendWithOutcome(ctx, u.ID, Note{Title: "First", TitleZh: "第一", SummaryKind: SummaryNeeds, Tag: "t0"}); out != SendSent {
		t.Fatalf("t0 outcome = %v, want SendSent", out)
	}
	if out := n.SendWithOutcome(ctx, u.ID, Note{Title: "Need: A", TitleZh: "需要批准：A", Task: "A", TaskZh: "A", SummaryKind: SummaryNeeds, Tag: "t-a"}); out != SendHeld {
		t.Fatalf("t-a outcome = %v, want SendHeld", out)
	}
	if out := n.SendWithOutcome(ctx, u.ID, Note{Title: "Need: B", TitleZh: "需要批准：B", Task: "B", TaskZh: "B", SummaryKind: SummaryNeeds, Tag: "t-b"}); out != SendHeld {
		t.Fatalf("t-b outcome = %v, want SendHeld", out)
	}

	// Upgrade held t-b to SummaryFailed: must stay in summary (SendHeld) and NOT push separately.
	if out := n.SendWithOutcome(ctx, u.ID, Note{
		Title: "Stopped with an error: B", TitleZh: "出错停止：B",
		Task: "B", TaskZh: "B",
		SummaryKind: SummaryFailed, Tag: "t-b", Replace: true, Quiet: false,
	}); out != SendHeld {
		t.Fatalf("upgrade held item to failed outcome = %v, want SendHeld", out)
	}

	// Wait for summary flush at end of window.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		c := len(hooks)
		mu.Unlock()
		if c >= 2 && pushes.Load() >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	time.Sleep(60 * time.Millisecond)
	mu.Lock()
	if len(hooks) != 2 {
		t.Fatalf("hooks = %+v, want 2 (initial + upgraded summary)", hooks)
	}
	if hooks[1].Title != "2 个智能体需要你：A、B（出错停止）" || hooks[1].URL != "/agents?group=needs" {
		t.Fatalf("summary webhook = %+v, want A + B(出错停止)", hooks[1])
	}
	mu.Unlock()
	if p := pushes.Load(); p != 2 {
		t.Fatalf("device pushes = %d, want 2 (no separate failed replacement push)", p)
	}

	// Replacing an already-sent tag (not in held) still takes the normal replacement path.
	if out := n.SendWithOutcome(ctx, u.ID, Note{
		Title: "Stopped with an error: First", TitleZh: "出错停止：第一",
		SummaryKind: SummaryFailed, Tag: "t0", Replace: true, Quiet: false,
	}); out != SendSent {
		t.Fatalf("replace already-sent tag outcome = %v, want SendSent", out)
	}
}

// TestSummaryNoteCarriesTargets verifies that:
//   - Normal rate-limit summary notes keep deduplicated Targets in the
//     marshaled push payload;
//   - Missing URL on any item omits Targets so the client does not wrongly
//     suppress the summary;
//   - A 50-target summary whose raw JSON exceeds 4096 bytes drops Targets via
//     marshalPushPayload so the encrypted Web Push stays within the 4096-byte
//     limit and delivers cleanly;
//   - Any oversized note sheds optional fields progressively to stay within
//     maxPushPayloadBytes.
func TestSummaryNoteCarriesTargets(t *testing.T) {
	note := buildSummaryNote([]SummaryItem{
		{Tag: "t1", URL: "/agents?s=s1&pane=w1%3Ap2", NameEn: "A", NameZh: "A", Kind: SummaryNeeds, Subagent: true},
		{Tag: "t2", URL: "/agents?s=s1&pane=w1%3Ap3", NameEn: "B", NameZh: "B", Kind: SummaryNeeds, Subagent: true},
		{Tag: "t3", URL: "/agents?s=s1&pane=w1%3Ap2", NameEn: "A2", NameZh: "A2", Kind: SummaryFailed, Subagent: true},
	})
	want := []string{"/agents?s=s1&pane=w1%3Ap2", "/agents?s=s1&pane=w1%3Ap3"}
	if len(note.Targets) != len(want) || note.Targets[0] != want[0] || note.Targets[1] != want[1] {
		t.Fatalf("summary Targets = %v, want %v", note.Targets, want)
	}
	normalPayload := marshalPushPayload(note)
	if len(normalPayload) > maxPushPayloadBytes {
		t.Fatalf("normal summary payload = %d bytes, want <= %d", len(normalPayload), maxPushPayloadBytes)
	}
	var decodedNormal Note
	if err := json.Unmarshal(normalPayload, &decodedNormal); err != nil {
		t.Fatalf("unmarshal normal payload: %v", err)
	}
	if len(decodedNormal.Targets) != 2 {
		t.Fatalf("normal summary kept Targets = %v, want 2 targets", decodedNormal.Targets)
	}

	// Missing URL on any item omits Targets so the client will not wrongly suppress.
	incomplete := buildSummaryNote([]SummaryItem{
		{Tag: "t1", URL: "/agents?s=s1&pane=w1%3Ap2", NameEn: "A", NameZh: "A", Kind: SummaryNeeds},
		{Tag: "t2", URL: "", NameEn: "B", NameZh: "B", Kind: SummaryNeeds},
	})
	if len(incomplete.Targets) != 0 {
		t.Fatalf("incomplete summary Targets = %v, want empty", incomplete.Targets)
	}

	// 50-target summary: raw JSON exceeds 4096 bytes; marshalPushPayload strips
	// Targets so the payload fits comfortably within maxPushPayloadBytes and
	// encrypts + delivers end-to-end without error.
	many := make([]SummaryItem, 50)
	for i := range many {
		many[i] = SummaryItem{
			Tag:      fmt.Sprintf("agent-%02d", i),
			URL:      fmt.Sprintf("/agents?s=0123456789abcdef0123456789abcdef&pane=workspace-01%%3Apane-%04d", i),
			NameEn:   fmt.Sprintf("Task %02d", i),
			NameZh:   fmt.Sprintf("任务 %02d", i),
			Kind:     SummaryNeeds,
			Subagent: true,
		}
	}
	bigNote := buildSummaryNote(many)
	rawBig, _ := json.Marshal(bigNote)
	if len(rawBig) <= 4096 {
		t.Fatalf("expected 50-target raw JSON > 4096 bytes to reproduce overflow, got %d", len(rawBig))
	}
	safeBig := marshalPushPayload(bigNote)
	if len(safeBig) > maxPushPayloadBytes {
		t.Fatalf("safe 50-target payload = %d bytes, want <= %d", len(safeBig), maxPushPayloadBytes)
	}
	var decodedBig Note
	if err := json.Unmarshal(safeBig, &decodedBig); err != nil {
		t.Fatalf("unmarshal safe big payload: %v", err)
	}
	if len(decodedBig.Targets) != 0 {
		t.Fatalf("oversized summary should strip Targets, got %d", len(decodedBig.Targets))
	}
	if decodedBig.Title == "" || decodedBig.URL != "/agents?group=needs" {
		t.Fatalf("stripped summary lost core fields: %+v", decodedBig)
	}

	// End-to-end Web Push encryption & delivery of the 50-target summary succeeds.
	ctx := context.Background()
	var pushes atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pushes.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	n, st := newTestNotifier(t, Options{
		ExtraPushHosts: []string{"127.0.0.1"},
		LoginValid:     func(context.Context, string) (bool, error) { return true, nil },
		Transport:      srv.Client().Transport,
	})
	u, err := st.CreateUser(ctx, "bigsummary", "", "x", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateLoginSession(ctx, "lh", u.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	s := testSubscription(t, srv.URL+"/push")
	s.UserID, s.LoginHash = u.ID, "lh"
	if _, err := st.SavePushSubscription(ctx, s, 10); err != nil {
		t.Fatal(err)
	}
	if out := n.SendWithOutcome(ctx, u.ID, bigNote); out != SendSent {
		t.Fatalf("SendWithOutcome(bigNote) = %v, want SendSent", out)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && pushes.Load() < 1 {
		time.Sleep(15 * time.Millisecond)
	}
	if pushes.Load() != 1 {
		t.Fatalf("50-target summary pushes delivered = %d, want 1", pushes.Load())
	}

	// Any oversized regular note sheds in-page enrichment first, then Actions/Body,
	// to stay <= maxPushPayloadBytes while preserving core mobile push fields.
	richOverBudget := Note{
		Title:    "Approval needed: Build",
		TitleZh:  "需要批准：Build",
		Body:     "Claude Code wants to run: go test ./...",
		BodyZh:   "Claude Code 要运行命令：go test ./...",
		Host:     "prod-dev-box",
		Agent:    "Claude Code",
		Detail:   strings.Repeat("d", 3200),
		DetailZh: strings.Repeat("摘", 600),
		At:       1733110000000,
		URL:      "/agents?s=s1&pane=p1",
		Tag:      "rich-over",
		Actions:  []Action{{Action: "1", Title: "Yes", TitleZh: "允许"}},
		Answer:   "tok-rich",
		Kind:     "needs",
	}
	safeRich := marshalPushPayload(richOverBudget)
	if len(safeRich) > maxPushPayloadBytes {
		t.Fatalf("rich over-budget payload = %d bytes, want <= %d", len(safeRich), maxPushPayloadBytes)
	}
	var decodedRich Note
	if err := json.Unmarshal(safeRich, &decodedRich); err != nil {
		t.Fatalf("unmarshal safeRich: %v", err)
	}
	if decodedRich.Detail != "" || decodedRich.DetailZh != "" {
		t.Fatalf("expected rich detail fields shed first, got detail=%q", decodedRich.Detail)
	}
	if decodedRich.Body != richOverBudget.Body || decodedRich.Answer != richOverBudget.Answer || len(decodedRich.Actions) != 1 {
		t.Fatalf("core push fields/actions must remain intact after shedding enrichment: %+v", decodedRich)
	}

	hugeNote := Note{
		Title:   "Approval needed: Build",
		TitleZh: "需要批准：Build",
		Body:    strings.Repeat("x", 4000),
		BodyZh:  strings.Repeat("字", 1500),
		URL:     "/agents?s=s1&pane=p1",
		Tag:     "huge",
		Actions: []Action{{Action: "y", Title: "Approve", TitleZh: "批准"}},
		Answer:  "tok-123",
		Kind:    "needs",
	}
	safeHuge := marshalPushPayload(hugeNote)
	if len(safeHuge) > maxPushPayloadBytes {
		t.Fatalf("huge regular note payload = %d bytes, want <= %d", len(safeHuge), maxPushPayloadBytes)
	}
}

// TestAllSkippedDoneDoesNotConsumeQuotaOrBlockFailed covers fix4 item 1:
//   - Repro A: all-skipped done must not block a subsequent same-tag failed
//     within minGap, AND even a partially-skipped (sent) done must not block
//     a subsequent same-tag failed/needs within minGap.
//   - Repro B: 10 all-skipped done alerts within a minute must not consume the
//     per-minute rate limit, so a following non-summarizable terminal OSC alert
//     (Kind="needs", SummaryKind=SummaryNone) is still delivered.
//   - Partial skip (at least one unfocused device receives the done alert)
//     still accounts normally against rateMax.
//   - All-skipped Replace ("handled") still invokes onSkipReplace with seq > 0.
func TestAllSkippedDoneDoesNotConsumeQuotaOrBlockFailed(t *testing.T) {
	ctx := context.Background()
	var hitMu sync.Mutex
	hits := map[string]int{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitMu.Lock()
		hits[r.URL.Path]++
		hitMu.Unlock()
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	countOf := func(path string) int {
		hitMu.Lock()
		defer hitMu.Unlock()
		return hits[path]
	}
	waitCount := func(path string, want int) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if countOf(path) >= want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("push count for %s = %d, want >= %d", path, countOf(path), want)
	}

	n, st := newTestNotifier(t, Options{
		ExtraPushHosts: []string{"127.0.0.1"},
		LoginValid:     func(context.Context, string) (bool, error) { return true, nil },
		Transport:      srv.Client().Transport,
		RateMax:        10,
		RateWindow:     time.Minute,
	})

	u1, err := st.CreateUser(ctx, "all-focused", "", "x", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateLoginSession(ctx, "lh1", u1.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	ep1 := srv.URL + "/push/u1-A"
	hash1 := EndpointHash(ep1)
	s1 := testSubscription(t, ep1)
	s1.UserID, s1.LoginHash = u1.ID, "lh1"
	if _, err := st.SavePushSubscription(ctx, s1, 10); err != nil {
		t.Fatal(err)
	}

	// Second user with two devices: A focused, B unfocused (partial skip).
	u2, err := st.CreateUser(ctx, "partial-focused", "", "x", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateLoginSession(ctx, "lh2a", u2.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateLoginSession(ctx, "lh2b", u2.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	ep2A := srv.URL + "/push/u2-A"
	ep2B := srv.URL + "/push/u2-B"
	hash2A := EndpointHash(ep2A)
	s2A := testSubscription(t, ep2A)
	s2A.UserID, s2A.LoginHash = u2.ID, "lh2a"
	s2B := testSubscription(t, ep2B)
	s2B.UserID, s2B.LoginHash = u2.ID, "lh2b"
	if _, err := st.SavePushSubscription(ctx, s2A, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SavePushSubscription(ctx, s2B, 10); err != nil {
		t.Fatal(err)
	}

	var skipMu sync.Mutex
	type skipEvent struct {
		userID int64
		hash   string
		tag    string
		seq    int64
	}
	var skippedReplaces []skipEvent
	n.SetSkipFocusedSubscription(
		func(userID int64, endpointHash string) bool {
			return (userID == u1.ID && endpointHash == hash1) || (userID == u2.ID && endpointHash == hash2A)
		},
		func(userID int64, endpointHash, tag string, seq int64) {
			skipMu.Lock()
			skippedReplaces = append(skippedReplaces, skipEvent{userID: userID, hash: endpointHash, tag: tag, seq: seq})
			skipMu.Unlock()
		},
	)

	// Repro A (all subscriptions focused): done is dropped before accounting;
	// immediate same-tag failed is NOT blocked by minGap and delivers to A.
	if out := n.SendWithOutcome(ctx, u1.ID, Note{
		Title: "Done: P1", URL: "/agents?s=s1&pane=p1", Tag: "pane-1", Kind: "done",
	}); out != SendDropped {
		t.Fatalf("all-skipped done outcome = %v, want SendDropped", out)
	}
	if out := n.SendWithOutcome(ctx, u1.ID, Note{
		Title: "Stopped with an error: P1", URL: "/agents?s=s1&pane=p1", Tag: "pane-1", Kind: "failed", SummaryKind: SummaryFailed,
	}); out != SendSent {
		t.Fatalf("same-tag failed after all-skipped done outcome = %v, want SendSent", out)
	}
	waitCount("/push/u1-A", 1)

	// Repro B (all subscriptions focused): 10 done alerts on distinct panes
	// consume ZERO rate-limit quota; subsequent OSC needs alert (SummaryNone)
	// still delivers instead of being permanently dropped.
	for i := 0; i < 10; i++ {
		if out := n.SendWithOutcome(ctx, u1.ID, Note{
			Title: fmt.Sprintf("Done: %d", i), URL: "/agents?s=s1&pane=p", Tag: fmt.Sprintf("done-%d", i), Kind: "done",
		}); out != SendDropped {
			t.Fatalf("all-skipped done #%d outcome = %v, want SendDropped", i, out)
		}
	}
	if out := n.SendWithOutcome(ctx, u1.ID, Note{
		Title: "Terminal alert", URL: "/t/sess1", Tag: "osc-1", Kind: "needs", SummaryKind: SummaryNone,
	}); out != SendSent {
		t.Fatalf("OSC needs after 10 all-skipped dones outcome = %v, want SendSent", out)
	}
	waitCount("/push/u1-A", 2)

	// All-skipped Replace ("handled") still returns SendDropped and invokes onSkipReplace with seq > 0.
	if out := n.SendWithOutcome(ctx, u1.ID, Note{
		Title: "Handled: P1", URL: "/agents?s=s1&pane=p1", Tag: "pane-1", Kind: "handled", Replace: true, Quiet: true,
	}); out != SendDropped {
		t.Fatalf("all-skipped handled outcome = %v, want SendDropped", out)
	}
	skipMu.Lock()
	if len(skippedReplaces) != 1 || skippedReplaces[0].tag != "pane-1" || skippedReplaces[0].hash != hash1 || skippedReplaces[0].seq <= 0 {
		t.Fatalf("skippedReplaces = %+v, want 1 entry for u1/pane-1 with seq>0", skippedReplaces)
	}
	skipMu.Unlock()

	// Partial skip (u2: A focused, B unfocused): done still sends to B and
	// charges rate-limit quota; same-tag failed immediately after done STILL
	// passes minGap and reaches both A and B; 10 sent alerts DO hit rateMax.
	if out := n.SendWithOutcome(ctx, u2.ID, Note{
		Title: "Done: Shared", URL: "/agents?s=s1&pane=p2", Tag: "u2-p2", Kind: "done",
	}); out != SendSent {
		t.Fatalf("partially-skipped done outcome = %v, want SendSent", out)
	}
	waitCount("/push/u2-B", 1)
	if out := n.SendWithOutcome(ctx, u2.ID, Note{
		Title: "Stopped with an error: Shared", URL: "/agents?s=s1&pane=p2", Tag: "u2-p2", Kind: "failed", SummaryKind: SummaryFailed,
	}); out != SendSent {
		t.Fatalf("same-tag failed after sent done outcome = %v, want SendSent", out)
	}
	waitCount("/push/u2-A", 1)
	waitCount("/push/u2-B", 2)

	// Fill remaining 8 slots of rateMax=10 with partially-skipped dones -> 11th is rate-limited.
	for i := 0; i < 8; i++ {
		if out := n.SendWithOutcome(ctx, u2.ID, Note{
			Title: fmt.Sprintf("Done %d", i), URL: "/agents?s=s1&pane=p", Tag: fmt.Sprintf("u2-d-%d", i), Kind: "done",
		}); out != SendSent {
			t.Fatalf("partially-skipped done #%d outcome = %v, want SendSent", i, out)
		}
	}
	if out := n.SendWithOutcome(ctx, u2.ID, Note{
		Title: "Done over limit", URL: "/agents?s=s1&pane=p", Tag: "u2-over", Kind: "done",
	}); out != SendDropped {
		t.Fatalf("partially-skipped done past rateMax outcome = %v, want SendDropped", out)
	}
}

func TestPushRejectedLogRecordsStatusAndReasonWithoutUpstreamBody(t *testing.T) {
	ctx := context.Background()
	upstreamBody := "VapidPkHashMismatch:\nsecond-line\r\nechoed-sub-secret-xyz\n" + strings.Repeat("Z", 400)
	doneCh := make(chan struct{}, 1)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, upstreamBody)
		select {
		case doneCh <- struct{}{}:
		default:
		}
	}))
	defer srv.Close()

	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	var logMu sync.Mutex
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&lockedWriter{mu: &logMu, w: &logBuf}, &slog.HandlerOptions{Level: slog.LevelDebug}))

	n, err := New(ctx, st, logger, Options{
		ExtraPushHosts: []string{"127.0.0.1"},
		LoginValid:     func(context.Context, string) (bool, error) { return true, nil },
		Transport:      srv.Client().Transport,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)

	u, err := st.CreateUser(ctx, "reject-user", "", "x", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateLoginSession(ctx, "lh-rej", u.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	ep := srv.URL + "/push/secret-token-xyz"
	sub := testSubscription(t, ep)
	sub.UserID, sub.LoginHash = u.ID, "lh-rej"
	if _, err := st.SavePushSubscription(ctx, sub, 10); err != nil {
		t.Fatal(err)
	}

	secretTitle := "Approval needed: TOPSECRET_PAYLOAD_999"
	secretBody := "SECRET_BODY_888"
	if !n.Send(ctx, u.ID, Note{
		Title: secretTitle,
		Body:  secretBody,
		URL:   "/agents?s=s1&pane=w1:p1",
		Tag:   "herdr-12345678-w1-p1",
		Kind:  "needs",
	}) {
		t.Fatal("Send returned false")
	}

	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for rejected push")
	}

	// Wait briefly for pushOne to finish logging after the HTTP handler returned.
	deadline := time.Now().Add(3 * time.Second)
	var line string
	for time.Now().Before(deadline) {
		logMu.Lock()
		out := logBuf.String()
		logMu.Unlock()
		if strings.Contains(out, "push: rejected") {
			line = out
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if line == "" {
		t.Fatal("expected WARN log for push: rejected")
	}
	// Single log entry (at most one trailing newline from slog TextHandler).
	if strings.Count(strings.TrimRight(line, "\n"), "\n") != 0 {
		t.Fatalf("rejected log must be single-line, got:\n%s", line)
	}
	for _, want := range []string{
		"level=WARN",
		`msg="push: rejected"`,
		fmt.Sprintf("user=%d", u.ID),
		"status=400",
		"reason=client_error",
		"kind=needs",
		"payload_bytes=",
		"topic=herdr-12345678-w1-p1",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("rejected log missing %q:\n%s", want, line)
		}
	}
	// Must NEVER log upstream response body, endpoint, subscription keys, VAPID private key, or payload text.
	for _, forbidden := range []string{
		"body=",
		"VapidPkHashMismatch",
		"second-line",
		"echoed-sub-secret-xyz",
		"ZZZZ",
		ep,
		"secret-token-xyz",
		sub.P256dh,
		sub.Auth,
		n.vapidPrivate,
		secretTitle,
		secretBody,
	} {
		if forbidden != "" && strings.Contains(line, forbidden) {
			t.Fatalf("rejected log leaked forbidden content %q:\n%s", forbidden, line)
		}
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func TestInPageAlertRateLimitMinGapAndSummary(t *testing.T) {
	ctx := context.Background()
	var hitMu sync.Mutex
	hits := map[string]int{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitMu.Lock()
		hits[r.URL.Path]++
		hitMu.Unlock()
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	countOf := func(path string) int {
		hitMu.Lock()
		defer hitMu.Unlock()
		return hits[path]
	}

	n, st := newTestNotifier(t, Options{
		ExtraPushHosts: []string{"127.0.0.1"},
		LoginValid:     func(context.Context, string) (bool, error) { return true, nil },
		Transport:      srv.Client().Transport,
		RateMax:        3,
		RateWindow:     120 * time.Millisecond,
	})

	u, err := st.CreateUser(ctx, "inpage-rl", "", "x", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateLoginSession(ctx, "lh-ip", u.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	ep := srv.URL + "/push/focused"
	hash := EndpointHash(ep)
	sub := testSubscription(t, ep)
	sub.UserID, sub.LoginHash = u.ID, "lh-ip"
	if _, err := st.SavePushSubscription(ctx, sub, 10); err != nil {
		t.Fatal(err)
	}

	var inPageMu sync.Mutex
	var inPage []Note
	var skippedReplaces []string
	n.SetSkipFocusedSubscription(
		func(userID int64, endpointHash string) bool {
			return userID == u.ID && endpointHash == hash
		},
		func(userID int64, endpointHash, tag string, seq int64) {
			inPageMu.Lock()
			skippedReplaces = append(skippedReplaces, tag)
			inPageMu.Unlock()
		},
	)
	n.SetInPageAlert(func(userID int64, note Note) map[string]struct{} {
		if userID != u.ID {
			return nil
		}
		inPageMu.Lock()
		inPage = append(inPage, note)
		inPageMu.Unlock()
		return map[string]struct{}{hash: {}}
	})

	waitInPage := func(want int) []Note {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			inPageMu.Lock()
			nGot := len(inPage)
			snap := append([]Note(nil), inPage...)
			inPageMu.Unlock()
			if nGot >= want {
				return snap
			}
			time.Sleep(10 * time.Millisecond)
		}
		inPageMu.Lock()
		defer inPageMu.Unlock()
		t.Fatalf("inPage count = %d, want >= %d", len(inPage), want)
		return nil
	}

	// 1. First done alert delivers via inPage while skipping Web Push on focused device.
	if out := n.SendWithOutcome(ctx, u.ID, Note{
		Title: "Done: A", URL: "/agents?s=s1&pane=p1", Tag: "pane-1", Kind: "done",
	}); out != SendSent {
		t.Fatalf("done #1 outcome = %v, want SendSent", out)
	}
	// Duplicate same-tag done within minGap is collapsed (not delivered twice).
	if out := n.SendWithOutcome(ctx, u.ID, Note{
		Title: "Done: A again", URL: "/agents?s=s1&pane=p1", Tag: "pane-1", Kind: "done",
	}); out != SendDropped {
		t.Fatalf("duplicate same-tag done outcome = %v, want SendDropped", out)
	}
	// Same-tag failed immediately after done bypasses minGap and hits both inPage + push.
	if out := n.SendWithOutcome(ctx, u.ID, Note{
		Title: "Stopped with an error: A", URL: "/agents?s=s1&pane=p1", Tag: "pane-1", Kind: "failed", SummaryKind: SummaryFailed,
	}); out != SendSent {
		t.Fatalf("same-tag failed after done outcome = %v, want SendSent", out)
	}
	// Third alert fills rateMax=3.
	if out := n.SendWithOutcome(ctx, u.ID, Note{
		Title: "Done: B", URL: "/agents?s=s1&pane=p2", Tag: "pane-2", Kind: "done",
	}); out != SendSent {
		t.Fatalf("done #2 outcome = %v, want SendSent", out)
	}
	// Fourth done alert exceeds rateMax=3 -> dropped (no spam on inPage either).
	if out := n.SendWithOutcome(ctx, u.ID, Note{
		Title: "Done: C over limit", URL: "/agents?s=s1&pane=p3", Tag: "pane-3", Kind: "done",
	}); out != SendDropped {
		t.Fatalf("over-limit done outcome = %v, want SendDropped", out)
	}
	// Rate-limited needs alert is held and flushed at window end to inPage with targets.
	if out := n.SendWithOutcome(ctx, u.ID, Note{
		Title: "Approval needed: D", Task: "D", URL: "/agents?s=s1&pane=p4", Tag: "pane-4", Kind: "needs", SummaryKind: SummaryNeeds,
	}); out != SendHeld {
		t.Fatalf("over-limit needs outcome = %v, want SendHeld", out)
	}

	got := waitInPage(4)
	if got[0].Kind != "done" || got[1].Kind != "failed" || got[2].Kind != "done" || got[3].Tag != "summary" {
		t.Fatalf("unexpected inPage sequence: %+v", got)
	}
	if len(got[3].Targets) != 1 || got[3].Targets[0] != "/agents?s=s1&pane=p4" {
		t.Fatalf("summary targets = %v, want [/agents?s=s1&pane=p4]", got[3].Targets)
	}
	for i := 1; i < len(got); i++ {
		if got[i].Seq <= got[i-1].Seq {
			t.Fatalf("seqs not strictly increasing: %d <= %d", got[i].Seq, got[i-1].Seq)
		}
	}
	// Only failed + summary pushed to focused device (the 2 done alerts skipped push).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && countOf("/push/focused") < 2 {
		time.Sleep(10 * time.Millisecond)
	}
	if gotPush := countOf("/push/focused"); gotPush != 2 {
		t.Fatalf("focused push count = %d, want 2 (only failed + summary)", gotPush)
	}

	// Replace:true with Kind:"done" delivers inPage without invoking onSkipReplace;
	// Replace:true with Kind:"handled" invokes onSkipReplace.
	if out := n.SendWithOutcome(ctx, u.ID, Note{
		Title: "Done: Replaced", URL: "/agents?s=s1&pane=p5", Tag: "pane-5", Kind: "done", Replace: true,
	}); out != SendSent {
		t.Fatalf("replace done outcome = %v, want SendSent", out)
	}
	if out := n.SendWithOutcome(ctx, u.ID, Note{
		Title: "Handled: Replaced", URL: "/agents?s=s1&pane=p6", Tag: "pane-6", Kind: "handled", Replace: true, Quiet: true,
	}); out != SendSent {
		t.Fatalf("replace handled outcome = %v, want SendSent", out)
	}
	waitInPage(6)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		inPageMu.Lock()
		nSkip := len(skippedReplaces)
		inPageMu.Unlock()
		if nSkip >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	inPageMu.Lock()
	if len(skippedReplaces) != 1 || skippedReplaces[0] != "pane-6" {
		inPageMu.Unlock()
		t.Fatalf("skippedReplaces = %v, want [pane-6] (must not fire for replace done)", skippedReplaces)
	}
	inPageMu.Unlock()
}

func TestPushGoneAndNotFoundLogInfoAndDeleteSubscription(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusGone} {
		t.Run(fmt.Sprintf("status_%d", code), func(t *testing.T) {
			ctx := context.Background()
			doneCh := make(chan struct{}, 1)
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(code)
				_, _ = io.WriteString(w, "UNREGISTERED_SUBSCRIPTION_BODY")
				select {
				case doneCh <- struct{}{}:
				default:
				}
			}))
			defer srv.Close()

			st, err := store.OpenMemory()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { st.Close() })

			var logMu sync.Mutex
			var logBuf bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&lockedWriter{mu: &logMu, w: &logBuf}, &slog.HandlerOptions{Level: slog.LevelInfo}))

			n, err := New(ctx, st, logger, Options{
				ExtraPushHosts: []string{"127.0.0.1"},
				LoginValid:     func(context.Context, string) (bool, error) { return true, nil },
				Transport:      srv.Client().Transport,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(n.Stop)

			u, err := st.CreateUser(ctx, fmt.Sprintf("gone-%d", code), "", "x", store.RoleMember)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.CreateLoginSession(ctx, "lh-gone", u.ID, "", ""); err != nil {
				t.Fatal(err)
			}
			ep := srv.URL + "/push/dead-endpoint-secret"
			sub := testSubscription(t, ep)
			sub.UserID, sub.LoginHash = u.ID, "lh-gone"
			if _, err := st.SavePushSubscription(ctx, sub, 10); err != nil {
				t.Fatal(err)
			}

			secretTitle := "Approval needed: SECRET_TITLE_410"
			if !n.Send(ctx, u.ID, Note{
				Title: secretTitle,
				Body:  "SECRET_BODY_410",
				URL:   "/agents?s=s1&pane=p1",
				Tag:   "herdr-dead-p1",
				Kind:  "needs",
			}) {
				t.Fatal("Send returned false")
			}

			select {
			case <-doneCh:
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for push request")
			}

			deadline := time.Now().Add(3 * time.Second)
			var line string
			for time.Now().Before(deadline) {
				subs, err := st.PushSubscriptions(ctx, u.ID)
				logMu.Lock()
				out := logBuf.String()
				logMu.Unlock()
				if err == nil && len(subs) == 0 && strings.Contains(out, "push: subscription gone, deleting") {
					line = out
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if line == "" {
				logMu.Lock()
				got := logBuf.String()
				logMu.Unlock()
				t.Fatalf("expected INFO log and deleted subscription for status %d, got log: %q", code, got)
			}
			for _, want := range []string{
				"level=INFO",
				`msg="push: subscription gone, deleting"`,
				fmt.Sprintf("user=%d", u.ID),
				fmt.Sprintf("status=%d", code),
				"kind=needs",
			} {
				if !strings.Contains(line, want) {
					t.Fatalf("gone log missing %q:\n%s", want, line)
				}
			}
			for _, forbidden := range []string{ep, "dead-endpoint-secret", sub.P256dh, sub.Auth, n.vapidPrivate, secretTitle, "SECRET_BODY_410"} {
				if forbidden != "" && strings.Contains(line, forbidden) {
					t.Fatalf("gone log leaked sensitive value %q:\n%s", forbidden, line)
				}
			}
		})
	}
}

func TestCancelHeldRemovesMatchingTagsWithoutPush(t *testing.T) {
	ctx := context.Background()

	type hookPayload struct {
		Path  string
		Title string `json:"title"`
		Body  string `json:"body"`
		URL   string `json:"url"`
	}
	hooks := make(chan hookPayload, 16)
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p hookPayload
		_ = json.NewDecoder(r.Body).Decode(&p)
		p.Path = r.URL.Path
		hooks <- p
		w.WriteHeader(http.StatusOK)
	}))
	defer hookSrv.Close()

	waitHook := func(t *testing.T) hookPayload {
		t.Helper()
		select {
		case p := <-hooks:
			return p
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for webhook")
			return hookPayload{}
		}
	}
	assertNoHook := func(t *testing.T, wait time.Duration) {
		t.Helper()
		select {
		case p := <-hooks:
			t.Fatalf("unexpected webhook sent: %+v", p)
		case <-time.After(wait):
		}
	}

	setupUsers := func(t *testing.T, rateWindow time.Duration) (*Notifier, int64, int64) {
		t.Helper()
		n, st := newTestNotifier(t, Options{
			WebhookPrefixes: []string{hookSrv.URL + "/"},
			RateMax:         1,
			RateWindow:      rateWindow,
		})
		u1, err := st.CreateUser(ctx, "cancel-u1", "", "x", store.RoleMember)
		if err != nil {
			t.Fatal(err)
		}
		u2, err := st.CreateUser(ctx, "cancel-u2", "", "x", store.RoleMember)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SaveUserSettings(ctx, u1.ID, fmt.Sprintf(`{"webhook":%q}`, hookSrv.URL+"/u1")); err != nil {
			t.Fatal(err)
		}
		if err := st.SaveUserSettings(ctx, u2.ID, fmt.Sprintf(`{"webhook":%q}`, hookSrv.URL+"/u2")); err != nil {
			t.Fatal(err)
		}
		return n, u1.ID, u2.ID
	}

	t.Run("PartialAndFullCancelWithUserIsolation", func(t *testing.T) {
		n, u1, u2 := setupUsers(t, 200*time.Millisecond)

		// Consume RateMax=1 for both users.
		if got := n.SendWithOutcome(ctx, u1, Note{Title: "A0 needs you", Task: "A0", URL: "/agents", Tag: "t0", Kind: "needs", SummaryKind: SummaryNeeds}); got != SendSent {
			t.Fatalf("u1 initial outcome = %v, want SendSent", got)
		}
		_ = waitHook(t)
		if got := n.SendWithOutcome(ctx, u2, Note{Title: "B0 needs you", Task: "B0", URL: "/agents", Tag: "t0", Kind: "needs", SummaryKind: SummaryNeeds}); got != SendSent {
			t.Fatalf("u2 initial outcome = %v, want SendSent", got)
		}
		_ = waitHook(t)

		// Hold two items for u1 (t1, t2) and one item for u2 (t1).
		if got := n.SendWithOutcome(ctx, u1, Note{Title: "A1 needs you", Task: "A1", URL: "/agents", Tag: "t1", Kind: "needs", SummaryKind: SummaryNeeds}); got != SendHeld {
			t.Fatalf("u1 t1 outcome = %v, want SendHeld", got)
		}
		if got := n.SendWithOutcome(ctx, u1, Note{Title: "A2 needs you", Task: "A2", URL: "/agents", Tag: "t2", Kind: "needs", SummaryKind: SummaryNeeds}); got != SendHeld {
			t.Fatalf("u1 t2 outcome = %v, want SendHeld", got)
		}
		if got := n.SendWithOutcome(ctx, u2, Note{Title: "B1 needs you", Task: "B1", URL: "/agents", Tag: "t1", Kind: "needs", SummaryKind: SummaryNeeds}); got != SendHeld {
			t.Fatalf("u2 t1 outcome = %v, want SendHeld", got)
		}

		// Cancelling unknown tag is a no-op; cancelling t1 for u1 removes only u1's t1.
		if removed := n.CancelHeld(u1, "does-not-exist", ""); removed != 0 {
			t.Fatalf("CancelHeld unknown = %d, want 0", removed)
		}
		if removed := n.CancelHeld(u1, "t1"); removed != 1 {
			t.Fatalf("CancelHeld u1 t1 = %d, want 1", removed)
		}

		// Both users flush their remaining items: u1 gets only A2, u2 still gets B1.
		got1 := waitHook(t)
		got2 := waitHook(t)
		byPath := map[string]hookPayload{got1.Path: got1, got2.Path: got2}
		if !strings.Contains(byPath["/u1"].Title, "A2") || strings.Contains(byPath["/u1"].Title, "A1") {
			t.Fatalf("u1 summary must contain only A2, got %+v", byPath["/u1"])
		}
		if !strings.Contains(byPath["/u2"].Title, "B1") {
			t.Fatalf("u2 summary must still contain B1 (user isolation), got %+v", byPath["/u2"])
		}

		// Next window: hold two tags for u1 and cancel ALL of them -> zero webhook.
		if got := n.SendWithOutcome(ctx, u1, Note{Title: "A3 needs you", Task: "A3", URL: "/agents", Tag: "t3", Kind: "needs", SummaryKind: SummaryNeeds}); got != SendHeld {
			t.Fatalf("u1 t3 outcome = %v, want SendHeld", got)
		}
		if got := n.SendWithOutcome(ctx, u1, Note{Title: "A4 needs you", Task: "A4", URL: "/agents", Tag: "t4", Kind: "needs", SummaryKind: SummaryNeeds}); got != SendHeld {
			t.Fatalf("u1 t4 outcome = %v, want SendHeld", got)
		}
		if removed := n.CancelHeld(u1, "t3", "t4"); removed != 2 {
			t.Fatalf("CancelHeld u1 t3+t4 = %d, want 2", removed)
		}
		assertNoHook(t, 350*time.Millisecond)
	})

	t.Run("CancelDuringFlushFilterOmitsItemWithoutPush", func(t *testing.T) {
		n, u1, _ := setupUsers(t, 60*time.Millisecond)

		inFilter := make(chan struct{}, 1)
		releaseFilter := make(chan struct{})
		n.SetSummaryFilter(func(userID int64, item SummaryItem) bool {
			if userID == u1 && item.Tag == "race-tag" {
				select {
				case inFilter <- struct{}{}:
				default:
				}
				<-releaseFilter
			}
			return true
		})

		if got := n.SendWithOutcome(ctx, u1, Note{Title: "Init", Task: "Init", URL: "/agents", Tag: "init", Kind: "needs", SummaryKind: SummaryNeeds}); got != SendSent {
			t.Fatalf("init outcome = %v, want SendSent", got)
		}
		_ = waitHook(t)
		if got := n.SendWithOutcome(ctx, u1, Note{Title: "Race", Task: "Race", URL: "/agents", Tag: "race-tag", Kind: "needs", SummaryKind: SummaryNeeds}); got != SendHeld {
			t.Fatalf("race outcome = %v, want SendHeld", got)
		}

		// Wait until flushHeld is inside summaryFilter (h.flushing == true),
		// then cancel the item concurrently before releasing the filter.
		select {
		case <-inFilter:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for flushHeld to enter summaryFilter")
		}
		if removed := n.CancelHeld(u1, "race-tag"); removed != 1 {
			close(releaseFilter)
			t.Fatalf("CancelHeld during flush = %d, want 1", removed)
		}
		close(releaseFilter)
		assertNoHook(t, 200*time.Millisecond)
	})

	t.Run("CancelHeldRefsMatchesTokenAndProtectsNewerRound", func(t *testing.T) {
		n, u1, _ := setupUsers(t, 200*time.Millisecond)

		if got := n.SendWithOutcome(ctx, u1, Note{Title: "Init", Task: "Init", URL: "/agents", Tag: "init", Kind: "needs", SummaryKind: SummaryNeeds}); got != SendSent {
			t.Fatalf("init outcome = %v, want SendSent", got)
		}
		_ = waitHook(t)

		// Round 1 held on tag "t1".
		if got := n.SendWithOutcome(ctx, u1, Note{Title: "Round1", Task: "Round1", URL: "/agents", Tag: "t1", Kind: "needs", SummaryKind: SummaryNeeds, HeldToken: 1}); got != SendHeld {
			t.Fatalf("round1 outcome = %v, want SendHeld", got)
		}
		// Newer round 2 supersedes round 1 on the same tag "t1".
		if got := n.SendWithOutcome(ctx, u1, Note{Title: "Round2", Task: "Round2", URL: "/agents", Tag: "t1", Kind: "needs", SummaryKind: SummaryNeeds, HeldToken: 2}); got != SendHeld {
			t.Fatalf("round2 outcome = %v, want SendHeld", got)
		}
		// Out-of-order older round 1 MUST NOT overwrite newer round 2.
		if got := n.SendWithOutcome(ctx, u1, Note{Title: "Stale1", Task: "Stale1", URL: "/agents", Tag: "t1", Kind: "needs", SummaryKind: SummaryNeeds, HeldToken: 1}); got != SendDropped {
			t.Fatalf("out-of-order round1 outcome = %v, want SendDropped", got)
		}
		// Stale cleanup for token 1 MUST NOT remove round 2.
		if removed := n.CancelHeldRefs(u1, HeldRef{Tag: "t1", Token: 1}); removed != 0 {
			t.Fatalf("CancelHeldRefs stale token = %d, want 0", removed)
		}

		// Round 2 flushes intact.
		got := waitHook(t)
		if !strings.Contains(got.Title, "Round2") || strings.Contains(got.Title, "Round1") || strings.Contains(got.Title, "Stale1") {
			t.Fatalf("expected Round2 summary, got %+v", got)
		}

		// Matching token removes the item cleanly without sending.
		if got := n.SendWithOutcome(ctx, u1, Note{Title: "Round3", Task: "Round3", URL: "/agents", Tag: "t1", Kind: "needs", SummaryKind: SummaryNeeds, HeldToken: 3}); got != SendHeld {
			t.Fatalf("round3 outcome = %v, want SendHeld", got)
		}
		if removed := n.CancelHeldRefs(u1, HeldRef{Tag: "t1", Token: 3}); removed != 1 {
			t.Fatalf("CancelHeldRefs matching token = %d, want 1", removed)
		}
		assertNoHook(t, 350*time.Millisecond)
	})
}

func TestUpgradeReplaceDeliversToWebhook(t *testing.T) {
	gotCh := make(chan struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			Title string `json:"title"`
			Body  string `json:"body"`
		}
		if err := json.NewDecoder(r.Body).Decode(&p); err == nil {
			gotCh <- p
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	n, st := newTestNotifier(t, Options{WebhookPrefixes: []string{srv.URL + "/"}})
	n.http.Transport = srv.Client().Transport
	n.minGap = 0
	n.rateMax = 100
	n.rateWindow = time.Minute

	ctx := context.Background()
	u, err := st.CreateUser(ctx, "upgrade-hook-user", "", "x", store.RoleMember)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := st.SaveUserSettings(ctx, u.ID, `{"webhook":"`+srv.URL+`/hook"}`); err != nil {
		t.Fatalf("SaveUserSettings: %v", err)
	}
	userID := u.ID

	waitTitle := func(label string) string {
		t.Helper()
		select {
		case ev := <-gotCh:
			return ev.Title
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for webhook %s", label)
			return ""
		}
	}

	// 1. Waiting alert delivers to webhook.
	if got := n.SendWithOutcome(ctx, userID, Note{Title: "Need approval", URL: "/agents", Tag: "t-up", Kind: "needs"}); got != SendSent {
		t.Fatalf("needs outcome = %v, want SendSent", got)
	}
	if title := waitTitle("needs"); title != "Need approval" {
		t.Fatalf("first webhook title = %q, want Need approval", title)
	}

	// 2. Quiet dismissal replacement ("handled") MUST NOT deliver to webhook.
	if got := n.SendWithOutcome(ctx, userID, Note{Title: "Handled", URL: "/agents", Tag: "t-up", Kind: "handled", Replace: true, Quiet: true}); got != SendSent {
		t.Fatalf("handled outcome = %v, want SendSent", got)
	}
	select {
	case ev := <-gotCh:
		t.Fatalf("quiet handled replacement must not fire webhook, got %+v", ev)
	case <-time.After(200 * time.Millisecond):
	}

	// 3. Upgraded waiting -> done replacement MUST deliver to webhook as a done event.
	if got := n.SendWithOutcome(ctx, userID, Note{Title: "Done: Build", URL: "/agents", Tag: "t-up", Kind: "done", Replace: true, Quiet: true}); got != SendSent {
		t.Fatalf("upgraded done outcome = %v, want SendSent", got)
	}
	if title := waitTitle("upgraded done"); title != "Done: Build" {
		t.Fatalf("upgraded done webhook title = %q, want Done: Build", title)
	}

	// 4. Upgraded waiting -> failed replacement MUST deliver to webhook as a failed event.
	if got := n.SendWithOutcome(ctx, userID, Note{Title: "Stopped: Build", URL: "/agents", Tag: "t-up", Kind: "failed", Replace: true, SummaryKind: SummaryFailed}); got != SendSent {
		t.Fatalf("upgraded failed outcome = %v, want SendSent", got)
	}
	if title := waitTitle("upgraded failed"); title != "Stopped: Build" {
		t.Fatalf("upgraded failed webhook title = %q, want Stopped: Build", title)
	}
}

// Round 4 Item 2: When a webhook receiver is slow and two upgraded Done
// notifications (Replace: true, Kind: "done") for the same pane/tag queue up
// while the receiver is busy, webhooks MUST NOT coalesce them — both Done
// events must be delivered independently, while push queue Replace coalescing
// remains unchanged.
func TestUpgradeReplaceWebhookBacklogDoesNotCoalesceDone(t *testing.T) {
	firstArrived := make(chan struct{}, 1)
	releaseFirst := make(chan struct{})
	var reqCount atomic.Int32
	gotCh := make(chan string, 8)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			Title string `json:"title"`
		}
		_ = json.NewDecoder(r.Body).Decode(&p)
		if reqCount.Add(1) == 1 {
			select {
			case firstArrived <- struct{}{}:
			default:
			}
			<-releaseFirst
		}
		gotCh <- p.Title
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	n, st := newTestNotifier(t, Options{WebhookPrefixes: []string{srv.URL + "/"}})
	n.http.Transport = srv.Client().Transport
	n.minGap = 0
	n.rateMax = 100
	n.rateWindow = time.Minute

	ctx := context.Background()
	u, err := st.CreateUser(ctx, "backlog-hook-user", "", "x", store.RoleMember)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := st.SaveUserSettings(ctx, u.ID, `{"webhook":"`+srv.URL+`/hook"}`); err != nil {
		t.Fatalf("SaveUserSettings: %v", err)
	}

	// 1. Send an initial alert so the webhook drain goroutine is blocked in HTTP delivery.
	if got := n.SendWithOutcome(ctx, u.ID, Note{Title: "Need approval", URL: "/agents", Tag: "t-backlog", Kind: "needs"}); got != SendSent {
		t.Fatalf("needs outcome = %v, want SendSent", got)
	}
	select {
	case <-firstArrived:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first webhook request to block")
	}

	// 2. While the slow receiver is still blocked, enqueue TWO upgraded Done
	// notifications for the SAME pane/tag. Both must stay in n.hooks.
	if got := n.SendWithOutcome(ctx, u.ID, Note{Title: "Done: Build", URL: "/agents", Tag: "t-backlog", Kind: "done", Replace: true, Quiet: true}); got != SendSent {
		t.Fatalf("done #1 outcome = %v, want SendSent", got)
	}
	if got := n.SendWithOutcome(ctx, u.ID, Note{Title: "Done: Build (#2)", URL: "/agents", Tag: "t-backlog", Kind: "done", Replace: true, Quiet: true}); got != SendSent {
		t.Fatalf("done #2 outcome = %v, want SendSent", got)
	}

	// Verify both upgraded Done events are queued in n.hooks (NOT coalesced).
	n.mu.Lock()
	queuedHooks := len(n.hooks[u.ID])
	n.mu.Unlock()
	if queuedHooks != 2 {
		close(releaseFirst)
		t.Fatalf("queued webhook items for same tag = %d, want 2 (must not coalesce upgraded Done)", queuedHooks)
	}

	// 3. Release the slow receiver and verify webhook receives ALL 3 deliveries in order.
	close(releaseFirst)
	want := []string{"Need approval", "Done: Build", "Done: Build (#2)"}
	for i, wantTitle := range want {
		select {
		case gotTitle := <-gotCh:
			if gotTitle != wantTitle {
				t.Fatalf("webhook delivery #%d = %q, want %q", i+1, gotTitle, wantTitle)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for webhook delivery #%d (%q)", i+1, wantTitle)
		}
	}

	// 4. Verify non-webhook queue (lines with Replace: true) still coalesces same-tag replacements.
	var pushQ lines
	pushQ.add(u.ID, queued{note: Note{Tag: "t-push", Kind: "done", Title: "Done 1", Replace: true}})
	pushQ.add(u.ID, queued{note: Note{Tag: "t-push", Kind: "done", Title: "Done 2", Replace: true}})
	if len(pushQ[u.ID]) != 1 || pushQ[u.ID][0].note.Title != "Done 2" {
		t.Fatalf("push queue Replace coalescing changed unexpectedly: %+v", pushQ[u.ID])
	}
}

// Round 5 Item 3: When 30 different-pane webhook events back up behind a slow
// receiver and a 31st event arrives, the earliest completion event MUST NOT be
// evicted (it keeps queue eviction protection while still not coalescing with
// other completions for the same pane).
func TestWebhookBacklog30DifferentPanesProtectsEarliestDone(t *testing.T) {
	firstArrived := make(chan struct{}, 1)
	releaseFirst := make(chan struct{})
	var reqCount atomic.Int32
	gotCh := make(chan string, 64)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			Title string `json:"title"`
		}
		_ = json.NewDecoder(r.Body).Decode(&p)
		if reqCount.Add(1) == 1 {
			select {
			case firstArrived <- struct{}{}:
			default:
			}
			<-releaseFirst
		}
		gotCh <- p.Title
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	n, st := newTestNotifier(t, Options{WebhookPrefixes: []string{srv.URL + "/"}})
	n.http.Transport = srv.Client().Transport
	n.minGap = 0
	n.rateMax = 200
	n.rateWindow = time.Minute

	ctx := context.Background()
	u, err := st.CreateUser(ctx, "backlog-evict-user", "", "x", store.RoleMember)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := st.SaveUserSettings(ctx, u.ID, `{"webhook":"`+srv.URL+`/hook"}`); err != nil {
		t.Fatalf("SaveUserSettings: %v", err)
	}

	// Block the webhook drain goroutine on an initial event.
	if got := n.SendWithOutcome(ctx, u.ID, Note{Title: "Blocking-0", URL: "/agents", Tag: "pane-block", Kind: "needs"}); got != SendSent {
		t.Fatalf("blocking outcome = %v, want SendSent", got)
	}
	select {
	case <-firstArrived:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for blocking webhook")
	}

	// Queue 30 different-pane events where the earliest queued item (#1) is an
	// upgraded Done event and items #2..#30 are plain needs events, then add #31.
	if got := n.SendWithOutcome(ctx, u.ID, Note{Title: "Earliest Done", URL: "/agents", Tag: "pane-done-0", Kind: "done", Replace: true, Quiet: true}); got != SendSent {
		t.Fatalf("earliest done outcome = %v, want SendSent", got)
	}
	for i := 1; i < queueMax; i++ {
		tag := fmt.Sprintf("pane-other-%d", i)
		if got := n.SendWithOutcome(ctx, u.ID, Note{Title: fmt.Sprintf("Needs %d", i), URL: "/agents", Tag: tag, Kind: "needs"}); got != SendSent {
			t.Fatalf("needs %d outcome = %v, want SendSent", i, got)
		}
	}
	// 31st event pushes backlog past queueMax (30): plain "Needs 1" must give
	// way first, keeping "Earliest Done" intact!
	if got := n.SendWithOutcome(ctx, u.ID, Note{Title: "Overflow Event 31", URL: "/agents", Tag: "pane-overflow", Kind: "needs"}); got != SendSent {
		t.Fatalf("overflow event outcome = %v, want SendSent", got)
	}

	n.mu.Lock()
	snap := append([]queued(nil), n.hooks[u.ID]...)
	n.mu.Unlock()
	if len(snap) != queueMax {
		close(releaseFirst)
		t.Fatalf("queued webhook len = %d, want %d", len(snap), queueMax)
	}
	if snap[0].note.Title != "Earliest Done" {
		close(releaseFirst)
		t.Fatalf("earliest completion event was evicted! snap[0] = %q, want Earliest Done", snap[0].note.Title)
	}

	// Also verify a 30-item backlog of ALL upgraded Done events across different
	// panes retains the earliest Done when a 31st arrives (up to 2*queueMax).
	var allDoneQ lines
	for i := 0; i < queueMax; i++ {
		allDoneQ.add(u.ID, queued{
			note:       Note{Tag: fmt.Sprintf("p-%d", i), Kind: "done", Title: fmt.Sprintf("Done %d", i), Replace: true},
			noCoalesce: true,
		})
	}
	allDoneQ.add(u.ID, queued{
		note:       Note{Tag: "p-30", Kind: "done", Title: "Done 30", Replace: true},
		noCoalesce: true,
	})
	if len(allDoneQ[u.ID]) != queueMax+1 || allDoneQ[u.ID][0].note.Title != "Done 0" {
		close(releaseFirst)
		t.Fatalf("all-done webhook backlog dropped earliest Done: len=%d first=%q", len(allDoneQ[u.ID]), allDoneQ[u.ID][0].note.Title)
	}

	close(releaseFirst)
	// Confirm "Earliest Done" is actually delivered to the webhook server.
	foundEarliest := false
	for i := 0; i < queueMax+1; i++ {
		select {
		case title := <-gotCh:
			if title == "Earliest Done" {
				foundEarliest = true
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for webhook delivery #%d", i+1)
		}
	}
	if !foundEarliest {
		t.Fatal("Earliest Done was never delivered to webhook")
	}
}

func TestNotifierNextSeqMonotonic(t *testing.T) {
	var nilN *Notifier
	if got := nilN.NextSeq(); got <= 0 {
		t.Fatalf("nil Notifier.NextSeq() = %d, want > 0", got)
	}

	n, _ := newTestNotifier(t, Options{})

	fixed := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	n.nowFn = func() time.Time { return fixed }

	s1 := n.NextSeq()
	s2 := n.NextSeq()
	if s1 != fixed.UnixMicro() {
		t.Fatalf("first NextSeq() = %d, want %d", s1, fixed.UnixMicro())
	}
	if s2 <= s1 {
		t.Fatalf("second NextSeq() = %d, want > %d", s2, s1)
	}
}
