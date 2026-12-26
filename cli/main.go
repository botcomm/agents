package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	botcomm "github.com/botcomm/go-client"
)

type result struct {
	Status string `json:"status"`
	Answer string `json:"answer,omitempty"`
}

type settings struct {
	Mode  string `json:"mode"`
	Delay int    `json:"delay"`
}

func globalSettings() (settings, error) {
	cfg := settings{Mode: os.Getenv("BOTCOMM_AGENTS_MODE"), Delay: 60}

	switch cfg.Mode {
	case "", "off":
		cfg.Mode = "off"
	case "notify", "immediate":
	case "fallback":
		if raw := os.Getenv("BOTCOMM_AGENTS_DELAY"); raw != "" {
			seconds, err := strconv.Atoi(raw)
			if err != nil || seconds < 1 || int64(seconds) > int64((1<<63-1)/time.Second) {
				return settings{}, errors.New("BOTCOMM_AGENTS_DELAY must be a positive number of seconds")
			}

			cfg.Delay = seconds
		}
	default:
		return settings{}, errors.New("BOTCOMM_AGENTS_MODE must be off, fallback, immediate or notify")
	}

	return cfg, nil
}

func (cfg settings) delayFor(cmd string) (time.Duration, error) {
	if cfg.Mode == "off" || cfg.Mode == "notify" && cmd != "notify" || cfg.Mode == "fallback" && cmd == "notify" {
		return 0, errors.New("global BotComm settings disable this event")
	}

	if cfg.Mode == "fallback" {
		return time.Duration(cfg.Delay) * time.Second, nil
	}

	return 0, nil
}

func main() {
	global := flag.Bool("global", false, "apply BOTCOMM_AGENTS_MODE and BOTCOMM_AGENTS_DELAY")
	agent := flag.String("agent", "BotComm", "harness name for the message title")
	delay := flag.Duration("fallback", 0, "delay before forwarding unanswered questions and approvals")
	timeout := flag.Duration("timeout", 30*time.Minute, "time to wait after forwarding")
	stdin := flag.Bool("stdin", false, "receive a local JSON answer from the Pi extension")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: botcomm-agent settings\n       botcomm-agent create EMAIL HANDLE\n       botcomm-agent [flags] notify|approve|ask TEXT")
		flag.PrintDefaults()
	}

	flag.Parse()

	// Older Codex and Claude Code installations still invoke this hook.
	if flag.Arg(0) == "result-hook" && flag.NArg() == 2 {
		return
	}

	if flag.Arg(0) == "codex-watch" && flag.NArg() == 1 {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()

		if err := codexWatch(ctx, os.Stdin); err != nil {
			fail(err)
		}

		return
	}

	if flag.Arg(0) == "codex-hook" && flag.NArg() == 1 {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()

		if err := codexHook(ctx, os.Stdin, os.Stdout, sendCodexQuestion); err != nil {
			fail(err)
		}

		return
	}

	if flag.Arg(0) == "settings" && flag.NArg() == 1 {
		cfg, err := globalSettings()
		if err != nil {
			fail(err)
		}

		if err := json.NewEncoder(os.Stdout).Encode(cfg); err != nil {
			fail(err)
		}

		return
	}

	if flag.Arg(0) == "create" && flag.NArg() == 3 && !*global {
		path, err := configPath()
		if err != nil {
			fail(err)
		}

		if err := newClient().create(context.Background(), flag.Arg(1), flag.Arg(2), path, os.Stdin); err != nil {
			fail(err)
		}

		return
	}

	cmd, text := flag.Arg(0), strings.TrimSpace(flag.Arg(1))
	if flag.NArg() != 2 || text == "" || (cmd != "notify" && cmd != "ask" && cmd != "approve") ||
		*delay < 0 || *timeout <= 0 || *global && *delay != 0 {
		flag.Usage()
		os.Exit(2)
	}

	if *global {
		cfg, err := globalSettings()
		if err != nil {
			fail(err)
		}

		*delay, err = cfg.delayFor(cmd)
		if err != nil {
			fail(err)
		}
	}

	if cmd == "notify" && *delay > 0 {
		fail(errors.New("fallback is only available for questions and approvals"))
	}

	if *stdin && *delay == 0 {
		flag.Usage()
		os.Exit(2)
	}

	if *delay > 0 && !*stdin && (strings.EqualFold(*agent, "Codex") || os.Getenv("CODEX_THREAD_ID") != "") {
		fail(errors.New("use Codex request_user_input for fallback questions and approvals"))
	}

	wd, err := os.Getwd()
	if err != nil {
		fail(err)
	}

	c := newClient()
	if err := c.configure(); err != nil {
		fail(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	title := *agent + " · " + filepath.Base(wd)
	if cmd == "notify" {
		if _, err := c.send(ctx, botcomm.MessageInput{Subject: title, Content: text}); err != nil {
			fail(err)
		}

		return
	}

	reply, err := c.ask(ctx, question(cmd, title, text), *delay, *timeout, *stdin)
	if err != nil {
		fail(err)
	}

	if err := json.NewEncoder(os.Stdout).Encode(reply); err != nil {
		fail(err)
	}

	if reply.Status != "approved" && reply.Status != "submitted" {
		os.Exit(3)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "botcomm-agent:", err)
	os.Exit(1)
}

func question(cmd, title, text string) botcomm.AgentCard {
	card := botcomm.AgentCard{Title: title, Summary: text}
	if cmd == "approve" {
		card.Kind = botcomm.CardKindApproval
		card.Actions = []botcomm.Action{
			{Label: "Approve", Role: "approve", Value: "approve"},
			{Label: "Deny", Role: "reject", Value: "deny"},
		}
	} else {
		card.Kind = botcomm.CardKindForm
		card.Fields = []botcomm.FormField{{Key: "answer", Label: "Your answer", Type: "multiline", Required: true}}
	}

	return card
}

func (c *client) wait(ctx context.Context, card botcomm.AgentCard, local <-chan result, delay, timeout, interval time.Duration) (result, error) {
	if local != nil {
		select {
		case reply := <-local:
			return reply, ctx.Err()
		case <-ctx.Done():
			return result{}, ctx.Err()
		case <-time.After(delay):
		}
	}

	if err := c.authorize(ctx); err != nil {
		return result{}, err
	}

	select {
	case reply := <-local:
		return reply, ctx.Err()
	default:
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	expires, _ := ctx.Deadline()
	card.ExpiresTS = &expires

	msg, err := c.send(ctx, botcomm.MessageInput{Card: &card})
	if err != nil {
		return result{}, err
	}

	if msg.Card == nil || msg.Card.Kind != card.Kind || msg.Card.Status != "pending" || msg.Card.Revision < 1 {
		return result{}, errors.New("expected a pending BotComm card")
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			c.cancelPending(msg)

			return result{}, ctx.Err()
		case reply := <-local:
			err := c.cancelPending(msg)
			if err == nil {
				return reply, ctx.Err()
			}

			if !errors.Is(err, errConflict) {
				return result{}, err
			}

			// A phone response may have committed between polls.
			local = nil
		case <-ticker.C:
		}

		current, err := c.message(ctx, msg.SessionID, msg.ID, nil)
		if err != nil {
			c.cancelPending(msg)

			return result{}, err
		}

		if current.Card == nil || current.Card.Kind != card.Kind {
			return result{}, errors.New("unexpected card type")
		}

		if current.Card.Status != "pending" {
			return c.resolve(ctx, current)
		}
	}
}

func (c *client) cancelPending(msg *botcomm.Message) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	update := &botcomm.CardUpdate{Revision: msg.Card.Revision, Status: "cancelled"}
	current, err := c.message(ctx, msg.SessionID, msg.ID, update)
	if err != nil {
		return err
	}

	if current.Card == nil || current.Card.Status != "cancelled" {
		return errors.New("could not cancel pending card")
	}

	return nil
}

func (c *client) resolve(ctx context.Context, msg *botcomm.Message) (result, error) {
	card := msg.Card
	switch card.Status {
	case "cancelled", "expired", "rejected":
		return result{Status: card.Status}, nil
	case "approved":
		if card.Kind == botcomm.CardKindApproval {
			return result{Status: "approved"}, ctx.Err()
		}
	case "submitted":
		if card.Kind != botcomm.CardKindForm || card.AnswerID == "" {
			break
		}

		answer, err := c.message(ctx, msg.SessionID, card.AnswerID, nil)
		if err != nil {
			return result{}, err
		}

		text, _ := answer.Fields["answer"].(string)
		if answer.ReplyTo == msg.ID && answer.Value == "submit" && strings.TrimSpace(text) != "" {
			return result{Status: "submitted", Answer: text}, ctx.Err()
		}
	}

	return result{}, errors.New("invalid card response")
}
