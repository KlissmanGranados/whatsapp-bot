// Command whatsapp-bot approves GitLab merge requests when an allowed
// WhatsApp contact sends /verificar <link>, <link>, ...
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"whatsapp-bot/internal/bot"
	"whatsapp-bot/internal/config"
	"whatsapp-bot/internal/gitlab"
	"whatsapp-bot/internal/whatsapp"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))

	cfg, err := config.Load(os.Getenv)
	if err != nil {
		log.Error("invalid configuration", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	wa, err := whatsapp.New(ctx, cfg.StoreDir, log)
	if err != nil {
		log.Error("open WhatsApp session", "error", err)
		os.Exit(1)
	}

	handler := bot.New(bot.Options{
		AllowedSenders: cfg.AllowedSenders,
		GitLabURL:      cfg.GitLabURL,
		MergeRequests:  gitlab.NewClient(cfg.GitLabURL, cfg.GitLabToken),
		Notifier:       wa,
		MaxMessageAge:  cfg.MaxMessageAge,
		Logger:         log,
	})
	worker := make(chan struct{})
	go func() { handler.Run(ctx); close(worker) }()

	err = wa.Run(ctx, handler)
	stop()
	<-worker // let an approval in progress finish before exiting
	if err != nil {
		log.Error("bot stopped", "error", err)
		os.Exit(1)
	}
}
