// Package bot decides how to answer incoming chat commands. It knows nothing
// about WhatsApp: the transport adapter resolves the sender's phone number
// and delivers the messages the bot emits through the Notifier port.
package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"whatsapp-bot/internal/command"
	"whatsapp-bot/internal/gitlab"
)

// MergeRequests is the port to the code review platform.
type MergeRequests interface {
	IsApprovedByMe(ctx context.Context, mr command.MergeRequest) (bool, error)
	Approve(ctx context.Context, mr command.MergeRequest) error
	Unapprove(ctx context.Context, mr command.MergeRequest) error
}

// Notifier delivers a text message to a chat. Implementations must keep the
// order of the messages sent to the same chat.
type Notifier interface {
	Notify(ctx context.Context, chat, text string)
}

// Message is an incoming chat message.
type Message struct {
	Chat        string // opaque chat address, passed back to the Notifier
	SenderPhone string // normalized phone number, digits only; empty when unknown
	Text        string
	SentAt      time.Time
}

// Options configures a Handler.
type Options struct {
	AllowedSenders []string // normalized phone numbers
	GitLabURL      *url.URL
	MergeRequests  MergeRequests
	Notifier       Notifier
	MaxMessageAge  time.Duration // 0 disables the check
	QueueSize      int           // pending approvals; defaults to 100
	JobTimeout     time.Duration // per merge request; defaults to 1 minute
	Logger         *slog.Logger
	Now            func() time.Time // defaults to time.Now
}

// Handler validates commands from allowed contacts and approves merge
// requests one at a time, in arrival order.
type Handler struct {
	allowed    map[string]struct{}
	gitlabURL  *url.URL
	mrs        MergeRequests
	notify     Notifier
	maxAge     time.Duration
	jobTimeout time.Duration
	log        *slog.Logger
	now        func() time.Time

	jobs    chan job
	mu      sync.Mutex
	pending int // queued plus in progress
}

type job struct {
	chat   string
	sender string
	mr     command.MergeRequest
}

// HelpText documents the available commands; /comandos replies with it.
const HelpText = `📋 *Comandos disponibles*

*/verificar* <link del MR>, <link del MR>, ...
Aprueba uno o varios merge requests. Separa los links con comas.
• Si el MR ya tenía tu aprobación, se revoca y se vuelve a aprobar.
• Las solicitudes se procesan en orden, una a la vez; si hay otras en curso, la tuya queda en cola.
• Recibes un aviso al empezar cada MR y otro con el resultado.
Ejemplo: /verificar https://gitlab.com/grupo/proyecto/-/merge_requests/12, https://gitlab.com/grupo/otro/-/merge_requests/7

*/comandos*
Muestra esta lista.`

const unknownCommandText = "❓ Comando desconocido. Escribe /comandos para ver los disponibles."

// New builds a Handler. Call Run to start processing approvals.
func New(opts Options) *Handler {
	allowed := make(map[string]struct{}, len(opts.AllowedSenders))
	for _, phone := range opts.AllowedSenders {
		allowed[phone] = struct{}{}
	}
	h := &Handler{
		allowed:    allowed,
		gitlabURL:  opts.GitLabURL,
		mrs:        opts.MergeRequests,
		notify:     opts.Notifier,
		maxAge:     opts.MaxMessageAge,
		jobTimeout: opts.JobTimeout,
		log:        opts.Logger,
		now:        opts.Now,
	}
	if h.log == nil {
		h.log = slog.New(slog.DiscardHandler)
	}
	if h.now == nil {
		h.now = time.Now
	}
	if h.jobTimeout <= 0 {
		h.jobTimeout = time.Minute
	}
	size := opts.QueueSize
	if size <= 0 {
		size = 100
	}
	h.jobs = make(chan job, size)
	return h
}

// IsCommand reports whether text looks like a command. Adapters use it to
// skip ordinary chat cheaply before resolving the sender.
func IsCommand(text string) bool {
	return strings.HasPrefix(strings.TrimSpace(text), "/")
}

// Handle answers a message without waiting for GitLab: approvals are queued
// for Run. Messages from contacts outside the allowlist are ignored
// silently, so the bot does not reveal itself to strangers.
func (h *Handler) Handle(ctx context.Context, m Message) {
	if !IsCommand(m.Text) {
		return
	}
	if _, ok := h.allowed[m.SenderPhone]; !ok || m.SenderPhone == "" {
		h.log.Warn("ignored command from a sender outside the allowlist", "sender", m.SenderPhone)
		return
	}
	if delay := h.now().Sub(m.SentAt); h.maxAge > 0 && delay > h.maxAge {
		h.log.Warn("ignored stale command", "sender", m.SenderPhone, "sent_at", m.SentAt)
		h.notify.Notify(ctx, m.Chat, fmt.Sprintf("⌛ Ignoré tu comando porque llegó con %s de retraso (el bot estaba desconectado). Envíalo de nuevo si aún aplica.", delay.Round(time.Minute)))
		return
	}

	cmd, err := command.Parse(m.Text, h.gitlabURL)
	switch {
	case errors.Is(err, command.ErrUnknownCommand):
		h.notify.Notify(ctx, m.Chat, unknownCommandText)
		return
	case err != nil:
		h.notify.Notify(ctx, m.Chat, "❌ "+err.Error())
		return
	case cmd.Kind == command.ListCommands:
		h.notify.Notify(ctx, m.Chat, HelpText)
		return
	}

	if len(cmd.Invalid) > 0 {
		lines := make([]string, 0, len(cmd.Invalid)+1)
		lines = append(lines, "❌ Links ignorados:")
		for _, e := range cmd.Invalid {
			lines = append(lines, "• "+e.Error())
		}
		h.notify.Notify(ctx, m.Chat, strings.Join(lines, "\n"))
	}
	for _, mr := range cmd.MRs {
		h.enqueue(ctx, job{chat: m.Chat, sender: m.SenderPhone, mr: mr})
	}
}

func (h *Handler) enqueue(ctx context.Context, j job) {
	// enqueue is the only producer and runs under mu, so a free slot checked
	// here is still free when the job is sent. The "queued" notice goes out
	// before the job is visible to the worker, so it always precedes the
	// worker's "approving" notice.
	h.mu.Lock()
	defer h.mu.Unlock()

	if len(h.jobs) == cap(h.jobs) {
		h.notify.Notify(ctx, j.chat, fmt.Sprintf("❌ No se pudo encolar %s: la cola está llena, intenta más tarde.", j.mr))
		return
	}
	if h.pending > 0 {
		h.notify.Notify(ctx, j.chat, fmt.Sprintf("⏳ En cola: %s (%d por delante)", j.mr, h.pending))
	}
	h.pending++
	h.jobs <- j
}

// Run approves queued merge requests one at a time until ctx is cancelled.
// A job in progress is finished first, so a re-approval is never cut between
// revoking and approving; Run returns after that.
func (h *Handler) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-h.jobs:
			if ctx.Err() != nil { // select picks randomly when both are ready
				return
			}
			h.process(ctx, j)
			h.mu.Lock()
			h.pending--
			h.mu.Unlock()
		}
	}
}

func (h *Handler) process(parent context.Context, j job) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), h.jobTimeout)
	defer cancel()

	// Notifications use the parent context so the outcome is still reported
	// when the GitLab calls time out.
	h.notify.Notify(parent, j.chat, fmt.Sprintf("🔄 Aprobando %s…", j.mr))

	result, err := h.approve(ctx, parent, j)
	if err != nil {
		h.log.Error("approval failed", "sender", j.sender, "mr", j.mr.String(), "error", err)
		h.notify.Notify(parent, j.chat, fmt.Sprintf("❌ No se pudo aprobar %s: %s", j.mr, err))
		return
	}
	h.log.Info("merge request approved", "sender", j.sender, "mr", j.mr.String(), "reapproved", result == reapproved)
	if result == reapproved {
		h.notify.Notify(parent, j.chat, fmt.Sprintf("✅ Aprobado de nuevo: %s", j.mr))
		return
	}
	h.notify.Notify(parent, j.chat, fmt.Sprintf("✅ Aprobado: %s", j.mr))
}

type approveResult int

const (
	approved approveResult = iota + 1
	reapproved
)

// approve approves j.mr, first removing an existing approval of the token
// user so the approval is renewed. Errors are user-facing.
func (h *Handler) approve(ctx, notifyCtx context.Context, j job) (approveResult, error) {
	already, err := h.mrs.IsApprovedByMe(ctx, j.mr)
	if err != nil {
		return 0, fmt.Errorf("no se pudo consultar su estado (%s)", describe(err))
	}

	result := approved
	if already {
		h.notify.Notify(notifyCtx, j.chat, fmt.Sprintf("♻️ %s ya estaba aprobado: revocando y aprobando de nuevo…", j.mr))
		if err := h.mrs.Unapprove(ctx, j.mr); err != nil {
			h.log.Error("unapprove failed", "mr", j.mr.String(), "error", err)
			return 0, fmt.Errorf("falló la revocación de la aprobación anterior (%s); puede que siga aprobado", describe(err))
		}
		result = reapproved
	}

	if err := h.mrs.Approve(ctx, j.mr); err != nil {
		if result == reapproved {
			return 0, fmt.Errorf("se revocó la aprobación anterior pero falló la nueva (%s); el MR quedó sin tu aprobación", describe(err))
		}
		return 0, errors.New(describe(err))
	}
	return result, nil
}

func describe(err error) string {
	var apiErr *gitlab.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case 401:
			return fmt.Sprintf("GitLab respondió 401: %s (token inválido o MR que este usuario no puede aprobar)", apiErr.Message)
		case 403:
			return "sin permiso para aprobar este MR (403)"
		case 404:
			return "el MR no existe o el token no tiene acceso (404)"
		}
		return fmt.Sprintf("GitLab respondió %d: %s", apiErr.StatusCode, apiErr.Message)
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return "GitLab no respondió a tiempo"
	}
	return "no se pudo contactar a GitLab"
}
