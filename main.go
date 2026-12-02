package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	"twitcasting-fcm-receiver/internal/fcm"
	"twitcasting-fcm-receiver/internal/log"
	"twitcasting-fcm-receiver/internal/subscriptions"

	"github.com/joho/godotenv"
	"github.com/spf13/pflag"
)

func main() {
	verbose := pflag.BoolP("verbose", "v", false, "Verbose output")
	listSubscriptions := pflag.BoolP("list-subs", "l", false, "List subscriptions")
	subscribeUsers := pflag.StringSlice("subscribe", nil, "Subscribe to channel(s); repeat the flag or separate names with commas")
	unsubscribeUsers := pflag.StringSlice("unsubscribe", nil, "Remove channel subscription(s); repeat the flag or separate names with commas")
	pflag.Parse()

	log.InitLogger(*verbose)
	godotenv.Load()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	managementCommands := 0
	if *listSubscriptions {
		managementCommands++
	}
	if len(*subscribeUsers) > 0 {
		managementCommands++
	}
	if len(*unsubscribeUsers) > 0 {
		managementCommands++
	}
	if managementCommands > 1 {
		log.Error("choose only one subscription command: --list-subs, --subscribe, or --unsubscribe")
		os.Exit(2)
	}
	if managementCommands > 0 {
		tc := subscriptions.NewClient()
		var err error
		switch {
		case *listSubscriptions:
			err = tc.ListSubscriptions(ctx)
		case len(*subscribeUsers) > 0:
			err = applySubscriptions(ctx, *subscribeUsers, tc.Subscribe)
		case len(*unsubscribeUsers) > 0:
			err = applySubscriptions(ctx, *unsubscribeUsers, tc.Unsubscribe)
		}
		if err != nil {
			log.Error("subscription command failed", "error", err)
			os.Exit(1)
		}
		return
	}

	url := os.Getenv("PUSH_URL")
	if url == "" {
		url = "wss://push.services.mozilla.com/"
	}
	backend := os.Getenv("PUSH_BACKEND")
	if backend == "" {
		backend = "mozilla"
	}
	var s *fcm.State
	var google *fcm.GoogleReceiver
	var err error
	switch backend {
	case "mozilla":
		s, err = fcm.LoadState()
		if err == nil {
			s.SiteToken = ""
		}
	case "google":
		google, err = fcm.NewGoogleReceiver()
	default:
		err = errors.New("PUSH_BACKEND must be mozilla or google")
	}
	if err != nil {
		log.Error("receiver configuration failed", "error", err)
		os.Exit(1)
	}

	ready := make(chan struct{}, 1)
	delay := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		log.Info("connecting to push service", "backend", backend)
		if backend == "google" {
			err = google.RunSession(ctx)
		} else {
			err = fcm.RunSession(ctx, s, url, ready)
		}
		log.Info("session ended", "reason", err)
		if time.Since(start) > time.Minute {
			delay = time.Second // 連線穩定過就重置退避
		}
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
		if delay *= 2; delay > 5*time.Minute {
			delay = 5 * time.Minute
		}
	}
}

func applySubscriptions(ctx context.Context, users []string, action func(context.Context, string) error) error {
	var failures []error
	for _, user := range users {
		user = strings.TrimPrefix(user, "@")
		if err := action(ctx, user); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
