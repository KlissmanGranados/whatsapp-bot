// Package whatsapp connects the bot to WhatsApp through whatsmeow, which
// speaks the WhatsApp Web multi-device protocol as a linked device.
package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3" // SQLite driver for the session store
	"github.com/mdp/qrterminal/v3"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"

	"whatsapp-bot/internal/bot"
)

const (
	sendTimeout = 30 * time.Second
	outboxSize  = 256
)

// Handler receives incoming messages; see bot.Handler. Handle must return
// quickly: it runs on whatsmeow's event loop.
type Handler interface {
	Handle(ctx context.Context, m bot.Message)
}

type outgoing struct {
	chat types.JID
	text string
}

// Client is a WhatsApp linked device. It implements bot.Notifier.
type Client struct {
	client *whatsmeow.Client
	log    *slog.Logger
	outbox chan outgoing
}

// New opens the session store in storeDir. Call Run to connect.
func New(ctx context.Context, storeDir string, log *slog.Logger) (*Client, error) {
	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		return nil, fmt.Errorf("create store directory: %w", err)
	}

	dsn := "file:" + filepath.Join(storeDir, "whatsapp.db") + "?_foreign_keys=on"
	container, err := sqlstore.New(ctx, "sqlite3", dsn, waLog.Stdout("Database", "WARN", true))
	if err != nil {
		return nil, fmt.Errorf("open session store: %w", err)
	}
	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		return nil, fmt.Errorf("load device: %w", err)
	}

	return &Client{
		client: whatsmeow.NewClient(device, waLog.Stdout("Client", "WARN", true)),
		log:    log,
		outbox: make(chan outgoing, outboxSize),
	}, nil
}

// Notify queues text for delivery to chat. Messages are sent one at a time,
// so their order is preserved.
func (c *Client) Notify(ctx context.Context, chat, text string) {
	jid, err := types.ParseJID(chat)
	if err != nil {
		c.log.Error("invalid chat address", "chat", chat, "error", err)
		return
	}
	select {
	case c.outbox <- outgoing{chat: jid, text: text}:
	case <-ctx.Done():
		c.log.Warn("dropped message: context done", "chat", chat)
	}
}

// Run links the device (showing a QR code on first start), passes incoming
// commands to h, delivers notifications and blocks until ctx is cancelled.
func (c *Client) Run(ctx context.Context, h Handler) error {
	c.client.AddEventHandler(c.onEvent(ctx, h))

	if err := c.connect(ctx); err != nil {
		return err
	}
	c.log.Info("connected to WhatsApp, waiting for commands")

	for {
		select {
		case <-ctx.Done():
			c.client.Disconnect()
			return nil
		case msg := <-c.outbox:
			c.send(ctx, msg)
		}
	}
}

func (c *Client) send(parent context.Context, msg outgoing) {
	ctx, cancel := context.WithTimeout(parent, sendTimeout)
	defer cancel()
	if _, err := c.client.SendMessage(ctx, msg.chat, &waE2E.Message{Conversation: proto.String(msg.text)}); err != nil {
		c.log.Error("send message", "chat", msg.chat.String(), "error", err)
	}
}

func (c *Client) connect(ctx context.Context) error {
	if c.client.Store.ID != nil {
		if err := c.client.Connect(); err != nil {
			return fmt.Errorf("connect: %w", err)
		}
		return nil
	}

	qrChan, err := c.client.GetQRChannel(ctx)
	if err != nil {
		return fmt.Errorf("get QR channel: %w", err)
	}
	if err := c.client.Connect(); err != nil {
		return fmt.Errorf("connect: %w", err)
	}

	fmt.Println("Scan this QR code with WhatsApp > Linked devices > Link a device:")
	for item := range qrChan {
		switch item.Event {
		case "code":
			qrterminal.GenerateHalfBlock(item.Code, qrterminal.L, os.Stdout)
		case "success":
			c.log.Info("device linked")
		default:
			c.log.Info("QR login event", "event", item.Event)
		}
	}

	if c.client.Store.ID == nil {
		c.client.Disconnect()
		return errors.New("device was not linked: QR code expired or was rejected")
	}
	return nil
}

func (c *Client) onEvent(ctx context.Context, h Handler) func(any) {
	return func(evt any) {
		msg, ok := evt.(*events.Message)
		if !ok || msg.Info.IsFromMe {
			return
		}
		text := messageText(msg.Message)
		if !bot.IsCommand(text) {
			return
		}
		// Handled inline, on whatsmeow's sequential event loop, so commands
		// are queued in the order they arrive. Handle only validates and
		// enqueues; GitLab calls and replies happen elsewhere.
		h.Handle(ctx, bot.Message{
			Chat:        msg.Info.Chat.String(),
			SenderPhone: c.senderPhone(ctx, msg.Info.MessageSource),
			Text:        text,
			SentAt:      msg.Info.Timestamp,
		})
	}
}

// senderPhone returns the sender's phone number. WhatsApp may identify users
// by an opaque LID instead of their number; in that case the alternative
// address or the LID-to-number mapping kept by whatsmeow is used.
func (c *Client) senderPhone(ctx context.Context, src types.MessageSource) string {
	return resolvePhone(ctx, src, c.client.Store.LIDs.GetPNForLID)
}

// lidLookup maps a LID to its phone number JID.
type lidLookup func(ctx context.Context, lid types.JID) (types.JID, error)

// resolvePhone returns "" when the number cannot be determined, so the
// caller's allowlist check fails closed.
func resolvePhone(ctx context.Context, src types.MessageSource, lookup lidLookup) string {
	for _, jid := range []types.JID{src.Sender, src.SenderAlt} {
		switch jid.Server {
		case types.DefaultUserServer:
			return jid.User
		case types.HiddenUserServer:
			pn, err := lookup(ctx, jid.ToNonAD())
			if err == nil && pn.Server == types.DefaultUserServer && pn.User != "" {
				return pn.User
			}
		}
	}
	return ""
}

func messageText(m *waE2E.Message) string {
	if text := m.GetConversation(); text != "" {
		return strings.TrimSpace(text)
	}
	return strings.TrimSpace(m.GetExtendedTextMessage().GetText())
}
