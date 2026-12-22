package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/diegovogel/klog/internal/mail"
	"github.com/diegovogel/klog/internal/secret"
)

// How long Close waits for queued error mail (Options.MailDrain): a command
// may take longer than a server, whose supervisor kills it at
// stopwaitsecs.
const (
	DefaultMailDrain = 60 * time.Second
	ServeMailDrain   = 15 * time.Second
)

// startErrorMail makes a.Logger mail what it logs at error. Until the data
// folder and the database are attached (UseData, UseStore), only
// KLOG_MAINTAINER_EMAIL gets it. The sender, and the log transport with it,
// log through inner, which mails nothing.
func (a *App) startErrorMail(inner *slog.Logger, sender mail.Sender) {
	cfg := a.Config
	a.errMail = mail.NewErrorHandler(mail.ErrorOptions{
		Next:    inner.Handler(),
		Sender:  sender,
		Site:    mail.Site{AppName: cfg.AppName, URL: cfg.URL, From: mailFrom(cfg)},
		Env:     cfg.Mail.MaintainerEmail,
		Now:     a.Clock.Now,
		Secrets: append([]secret.Value{cfg.Secret, cfg.Mail.SMTPPassword}, cfg.PreviousSecrets...),
	})
	a.Logger = slog.New(a.errMail)
}

// DrainErrorMail waits until no error mail waits to be sent, or ctx ends.
func (a *App) DrainErrorMail(ctx context.Context) error { return a.errMail.Drain(ctx) }

// stopErrorMail sends what is queued, for up to Options.MailDrain, and mails
// nothing after it: the database is about to close.
func (a *App) stopErrorMail() {
	if a.errMail == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), a.mailDrain)
	defer cancel()
	if err := a.errMail.Close(ctx); err != nil {
		a.Logger.Warn("Error mail was not sent before the stop", "error", err.Error())
	}
}
