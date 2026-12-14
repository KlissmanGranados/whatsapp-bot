package bot

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"whatsapp-bot/internal/command"
	"whatsapp-bot/internal/gitlab"
)

const (
	allowedPhone = "584121234567"
	chatA        = "chat-a"
	chatB        = "chat-b"
)

var (
	now     = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	baseURL = &url.URL{Scheme: "https", Host: "gitlab.example.com"}
)

func link(project string, iid int) string {
	return fmt.Sprintf("https://gitlab.example.com/%s/-/merge_requests/%d", project, iid)
}

// fakeMRs records calls and simulates approval state per merge request.
type fakeMRs struct {
	mu           sync.Mutex
	calls        []string
	approved     map[string]bool
	checkErr     error
	unapproveErr error
	approveErr   error
}

func (f *fakeMRs) record(call string, mr command.MergeRequest) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call+" "+mr.String())
}

func (f *fakeMRs) IsApprovedByMe(_ context.Context, mr command.MergeRequest) (bool, error) {
	f.record("check", mr)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.approved[mr.String()], f.checkErr
}

func (f *fakeMRs) Approve(_ context.Context, mr command.MergeRequest) error {
	f.record("approve", mr)
	return f.approveErr
}

func (f *fakeMRs) Unapprove(_ context.Context, mr command.MergeRequest) error {
	f.record("unapprove", mr)
	return f.unapproveErr
}

func (f *fakeMRs) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

type note struct{ chat, text string }

type fakeNotifier struct{ notes chan note }

func (n *fakeNotifier) Notify(_ context.Context, chat, text string) { n.notes <- note{chat, text} }

// expect reads the next notifications and compares them with want.
func (n *fakeNotifier) expect(t *testing.T, want ...note) {
	t.Helper()
	for i, w := range want {
		select {
		case got := <-n.notes:
			if got != w {
				t.Fatalf("notification %d = %+v, want %+v", i, got, w)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for notification %d: %+v", i, w)
		}
	}
}

func (n *fakeNotifier) expectNone(t *testing.T) {
	t.Helper()
	select {
	case got := <-n.notes:
		t.Fatalf("unexpected notification %+v", got)
	case <-time.After(50 * time.Millisecond):
	}
}

type fixture struct {
	h        *Handler
	mrs      *fakeMRs
	notifier *fakeNotifier
}

func newFixture(t *testing.T, queueSize int) *fixture {
	t.Helper()
	f := &fixture{mrs: &fakeMRs{approved: map[string]bool{}}, notifier: &fakeNotifier{notes: make(chan note, 100)}}
	f.h = New(Options{
		AllowedSenders: []string{allowedPhone},
		GitLabURL:      baseURL,
		MergeRequests:  f.mrs,
		Notifier:       f.notifier,
		MaxMessageAge:  5 * time.Minute,
		QueueSize:      queueSize,
		Now:            func() time.Time { return now },
	})
	return f
}

func (f *fixture) start(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.h.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
}

func (f *fixture) send(chat, text string) {
	f.h.Handle(context.Background(), Message{Chat: chat, SenderPhone: allowedPhone, Text: text, SentAt: now})
}

func TestHandleIgnoresMessagesItMustNotAnswer(t *testing.T) {
	tests := []struct {
		name string
		msg  Message
	}{
		{name: "contact outside the allowlist", msg: Message{SenderPhone: "34600111222", Text: "/verificar " + link("a/b", 1), SentAt: now}},
		{name: "unresolved sender", msg: Message{SenderPhone: "", Text: "/comandos", SentAt: now}},
		{name: "ordinary chat", msg: Message{SenderPhone: allowedPhone, Text: "hola, ¿cómo vas?", SentAt: now}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, 0)
			f.start(t)

			tt.msg.Chat = chatA
			f.h.Handle(context.Background(), tt.msg)

			f.notifier.expectNone(t)
			if calls := f.mrs.Calls(); len(calls) != 0 {
				t.Fatalf("GitLab calls = %v, want none", calls)
			}
		})
	}
}

func TestHandleAnswersCommandsThatNeedNoApproval(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{name: "list commands", text: "/comandos", want: HelpText},
		{name: "revoke is no longer available", text: "/revokar " + link("a/b", 1), want: unknownCommandText},
		{name: "unknown command", text: "/ayuda", want: unknownCommandText},
		{name: "verify without links", text: "/verificar", want: "❌ uso: /verificar <link del MR>, <link del MR>, ..."},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, 0)

			f.send(chatA, tt.text)

			f.notifier.expect(t, note{chatA, tt.want})
			f.notifier.expectNone(t)
		})
	}
}

func TestHelpTextDocumentsEveryCommand(t *testing.T) {
	for _, want := range []string{"/verificar", "/comandos", "comas", "revoca y se vuelve a aprobar", "cola"} {
		if !strings.Contains(HelpText, want) {
			t.Errorf("HelpText does not mention %q", want)
		}
	}
	if strings.Contains(HelpText, "/revokar") {
		t.Error("HelpText still documents /revokar")
	}
}

func TestVerifyReportsProgressAndOutcome(t *testing.T) {
	apiErr := func(status int) error { return &gitlab.APIError{StatusCode: status, Message: "x"} }

	tests := []struct {
		name         string
		approved     bool
		checkErr     error
		unapproveErr error
		approveErr   error
		wantNotes    []string
		wantCalls    []string
	}{
		{
			name:      "not yet approved",
			wantNotes: []string{"🔄 Aprobando a/b!1…", "✅ Aprobado: a/b!1"},
			wantCalls: []string{"check a/b!1", "approve a/b!1"},
		},
		{
			name:      "already approved is revoked and approved again",
			approved:  true,
			wantNotes: []string{"🔄 Aprobando a/b!1…", "♻️ a/b!1 ya estaba aprobado: revocando y aprobando de nuevo…", "✅ Aprobado de nuevo: a/b!1"},
			wantCalls: []string{"check a/b!1", "unapprove a/b!1", "approve a/b!1"},
		},
		{
			name:      "status check fails",
			checkErr:  apiErr(404),
			wantNotes: []string{"🔄 Aprobando a/b!1…", "❌ No se pudo aprobar a/b!1: no se pudo consultar su estado (el MR no existe o el token no tiene acceso (404))"},
			wantCalls: []string{"check a/b!1"},
		},
		{
			name:       "approval is rejected",
			approveErr: apiErr(403),
			wantNotes:  []string{"🔄 Aprobando a/b!1…", "❌ No se pudo aprobar a/b!1: sin permiso para aprobar este MR (403)"},
			wantCalls:  []string{"check a/b!1", "approve a/b!1"},
		},
		{
			name:         "revoking the previous approval fails",
			approved:     true,
			unapproveErr: apiErr(401),
			wantNotes: []string{"🔄 Aprobando a/b!1…", "♻️ a/b!1 ya estaba aprobado: revocando y aprobando de nuevo…",
				"❌ No se pudo aprobar a/b!1: falló la revocación de la aprobación anterior (GitLab respondió 401: x (token inválido o MR que este usuario no puede aprobar)); puede que siga aprobado"},
			wantCalls: []string{"check a/b!1", "unapprove a/b!1"},
		},
		{
			name:       "approving again after revoking fails",
			approved:   true,
			approveErr: apiErr(500),
			wantNotes: []string{"🔄 Aprobando a/b!1…", "♻️ a/b!1 ya estaba aprobado: revocando y aprobando de nuevo…",
				"❌ No se pudo aprobar a/b!1: se revocó la aprobación anterior pero falló la nueva (GitLab respondió 500: x); el MR quedó sin tu aprobación"},
			wantCalls: []string{"check a/b!1", "unapprove a/b!1", "approve a/b!1"},
		},
		{
			name:       "GitLab times out",
			approveErr: fmt.Errorf("gitlab: POST: %w", context.DeadlineExceeded),
			wantNotes:  []string{"🔄 Aprobando a/b!1…", "❌ No se pudo aprobar a/b!1: GitLab no respondió a tiempo"},
			wantCalls:  []string{"check a/b!1", "approve a/b!1"},
		},
		{
			name:       "connection errors do not leak internal details",
			approveErr: errors.New("dial tcp 10.0.0.5:443: connection refused"),
			wantNotes:  []string{"🔄 Aprobando a/b!1…", "❌ No se pudo aprobar a/b!1: no se pudo contactar a GitLab"},
			wantCalls:  []string{"check a/b!1", "approve a/b!1"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, 0)
			f.mrs.approved["a/b!1"] = tt.approved
			f.mrs.checkErr, f.mrs.unapproveErr, f.mrs.approveErr = tt.checkErr, tt.unapproveErr, tt.approveErr
			f.start(t)

			f.send(chatA, "/verificar "+link("a/b", 1))

			for _, text := range tt.wantNotes {
				f.notifier.expect(t, note{chatA, text})
			}
			f.notifier.expectNone(t)
			if got := f.mrs.Calls(); fmt.Sprint(got) != fmt.Sprint(tt.wantCalls) {
				t.Fatalf("GitLab calls = %v, want %v", got, tt.wantCalls)
			}
		})
	}
}

func TestVerifyQueuesApprovalsInArrivalOrder(t *testing.T) {
	f := newFixture(t, 0)

	// The worker is not running yet, so everything stays queued.
	f.send(chatA, "/verificar "+link("a/b", 1)+", https://evil.example.com/x/y/-/merge_requests/9, "+link("c/d", 2))
	f.notifier.expect(t,
		note{chatA, "❌ Links ignorados:\n• https://evil.example.com/x/y/-/merge_requests/9: link de merge request inválido: debe ser de https://gitlab.example.com"},
		note{chatA, "⏳ En cola: c/d!2 (1 por delante)"},
	)

	f.send(chatB, "/verificar "+link("e/f", 3))
	f.notifier.expect(t, note{chatB, "⏳ En cola: e/f!3 (2 por delante)"})

	f.start(t)
	f.notifier.expect(t,
		note{chatA, "🔄 Aprobando a/b!1…"}, note{chatA, "✅ Aprobado: a/b!1"},
		note{chatA, "🔄 Aprobando c/d!2…"}, note{chatA, "✅ Aprobado: c/d!2"},
		note{chatB, "🔄 Aprobando e/f!3…"}, note{chatB, "✅ Aprobado: e/f!3"},
	)

	want := []string{"check a/b!1", "approve a/b!1", "check c/d!2", "approve c/d!2", "check e/f!3", "approve e/f!3"}
	if got := f.mrs.Calls(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("GitLab calls = %v, want %v", got, want)
	}

	// Once the queue is drained a new request starts right away.
	f.send(chatA, "/verificar "+link("g/h", 4))
	f.notifier.expect(t, note{chatA, "🔄 Aprobando g/h!4…"}, note{chatA, "✅ Aprobado: g/h!4"})
}

func TestVerifyRejectsRequestsWhenTheQueueIsFull(t *testing.T) {
	f := newFixture(t, 1)

	f.send(chatA, "/verificar "+link("a/b", 1)+", "+link("c/d", 2))

	f.notifier.expect(t, note{chatA, "❌ No se pudo encolar c/d!2: la cola está llena, intenta más tarde."})
	f.notifier.expectNone(t)

	f.start(t)
	f.notifier.expect(t, note{chatA, "🔄 Aprobando a/b!1…"}, note{chatA, "✅ Aprobado: a/b!1"})
}

func TestStaleCommandIsIgnoredWithANotice(t *testing.T) {
	f := newFixture(t, 0)
	f.start(t)

	f.h.Handle(context.Background(), Message{Chat: chatA, SenderPhone: allowedPhone, Text: "/verificar " + link("a/b", 1), SentAt: now.Add(-42 * time.Minute)})

	f.notifier.expect(t, note{chatA, "⌛ Ignoré tu comando porque llegó con 42m0s de retraso (el bot estaba desconectado). Envíalo de nuevo si aún aplica."})
	f.notifier.expectNone(t)
	if calls := f.mrs.Calls(); len(calls) != 0 {
		t.Fatalf("GitLab calls = %v, want none", calls)
	}
}

// blockingMRs approves only after release is closed, so a test can cancel
// Run while a job is in progress.
type blockingMRs struct {
	fakeMRs
	started chan struct{}
	release chan struct{}
}

func (b *blockingMRs) Approve(ctx context.Context, mr command.MergeRequest) error {
	close(b.started)
	<-b.release
	if err := ctx.Err(); err != nil {
		return err
	}
	return b.fakeMRs.Approve(ctx, mr)
}

func TestRunFinishesTheJobInProgressOnShutdown(t *testing.T) {
	mrs := &blockingMRs{fakeMRs: fakeMRs{approved: map[string]bool{}}, started: make(chan struct{}), release: make(chan struct{})}
	notifier := &fakeNotifier{notes: make(chan note, 100)}
	h := New(Options{AllowedSenders: []string{allowedPhone}, GitLabURL: baseURL, MergeRequests: mrs, Notifier: notifier, Now: func() time.Time { return now }})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { h.Run(ctx); close(done) }()

	h.Handle(context.Background(), Message{Chat: chatA, SenderPhone: allowedPhone, Text: "/verificar " + link("a/b", 1) + ", " + link("c/d", 2), SentAt: now})
	<-mrs.started
	cancel()
	close(mrs.release)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after shutdown")
	}
	want := []string{"check a/b!1", "approve a/b!1"}
	if got := mrs.Calls(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("GitLab calls = %v, want %v (current job finished, queued job not started)", got, want)
	}
}

func TestVerifyWithoutMaxAgeAcceptsOldCommands(t *testing.T) {
	f := newFixture(t, 0)
	f.h.maxAge = 0
	f.start(t)

	f.h.Handle(context.Background(), Message{Chat: chatA, SenderPhone: allowedPhone, Text: "/verificar " + link("a/b", 1), SentAt: time.Unix(0, 0)})

	f.notifier.expect(t, note{chatA, "🔄 Aprobando a/b!1…"}, note{chatA, "✅ Aprobado: a/b!1"})
}
