package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	botcomm "github.com/botcomm/go-client"
)

type codexEvent struct {
	Event   string `json:"hook_event_name"`
	Session string `json:"session_id"`
	Turn    string `json:"turn_id"`
	Agent   string `json:"agent_id"`
	Cwd     string `json:"cwd"`
	Prompt  string `json:"prompt"`
	Tool    string `json:"tool_name"`
	Input   struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	} `json:"tool_input"`
}

var (
	sessionName    = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
	privateCommand = regexp.MustCompile(`(?i)(password|passwd|secret|token|credential|authorization|bearer|private.key|api[_-]?key|access.key|cookie|\.env\b|\.ssh|/users/|/home/|https?://|\bgh[pousr]_|\bsk-|\bAKIA|--auth\b|--user\b|[a-z0-9_+/=-]{40,})`)
)

func codexCacheDir() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}

	return filepath.Join(dir, "botcomm", "codex"), nil
}

func codexSettings(event codexEvent) (settings, error) {
	if !sessionName.MatchString(event.Session) {
		return settings{}, errors.New("invalid Codex session")
	}

	dir, err := codexCacheDir()
	if err != nil {
		return settings{}, err
	}

	path := filepath.Join(dir, event.Session+".json")
	if event.Event == "UserPromptSubmit" {
		args := strings.Fields(event.Prompt)
		if len(args) == 0 || args[0] != "$botcomm" {
			return settings{}, nil
		}

		cfg := settings{Mode: "off"}
		switch {
		case len(args) == 1 || len(args) == 2 && args[1] == "fallback":
			cfg = settings{Mode: "fallback", Delay: 60}
		case len(args) == 2 && (args[1] == "immediate" || args[1] == "notify"):
			cfg.Mode = args[1]
		case len(args) == 3 && args[1] == "fallback":
			delay, err := time.ParseDuration(args[2])
			if err == nil && delay >= time.Second && delay%time.Second == 0 {
				cfg = settings{Mode: "fallback", Delay: int(delay / time.Second)}
			}
		}

		if err := os.MkdirAll(dir, 0700); err != nil {
			return settings{}, err
		}

		data, err := json.Marshal(cfg)
		if err != nil {
			return settings{}, err
		}

		return cfg, os.WriteFile(path, data, 0600)
	}

	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return globalSettings()
	}

	if err != nil {
		return settings{}, err
	}

	var cfg settings
	if err := json.Unmarshal(data, &cfg); err != nil {
		return settings{}, err
	}

	return cfg, nil
}

func localOnly(text string) bool {
	return privateCommand.MatchString(text) || strings.IndexFunc(text, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	}) >= 0
}

type codexQuestion func(context.Context, botcomm.MessageInput) (result, error)

func codexHook(ctx context.Context, input io.Reader, output io.Writer, approve codexQuestion) error {
	var event codexEvent
	if err := json.NewDecoder(input).Decode(&event); err != nil {
		return err
	}

	if event.Agent != "" {
		return nil
	}

	if event.Event == "UserPromptSubmit" {
		_, err := codexSettings(event)

		return err
	}

	command := event.Input.Command
	if event.Event != "PermissionRequest" || event.Tool != "Bash" || strings.TrimSpace(command) == "" || event.Cwd == "" {
		return nil
	}

	cfg, err := codexSettings(event)
	if err != nil {
		return err
	}

	if cfg.Mode != "immediate" {
		return nil
	}

	card, ok := commandCard(event.Cwd, command, event.Input.Description)
	if !ok {
		return nil
	}

	reply, err := approve(ctx, botcomm.MessageInput{Card: &card})
	decision := map[string]string{"behavior": "deny"}
	if err != nil || ctx.Err() != nil {
		decision["message"] = "BotComm could not confirm approval. Check the connection and agent settings."
	} else if reply.Status == "approved" {
		decision["behavior"] = "allow"
	}

	return json.NewEncoder(output).Encode(map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName": "PermissionRequest",
			"decision":      decision,
		},
	})
}

func commandCard(cwd, command, reason string) (botcomm.AgentCard, bool) {
	project := filepath.Base(cwd)
	if cwd == "" || strings.TrimSpace(command) == "" || strings.Contains(strings.ToLower(command), "botcomm") ||
		len(command)+len(reason) > 1200 || localOnly(command) || localOnly(reason) || localOnly(project) {
		return botcomm.AgentCard{}, false
	}

	text := "Allow this command once?\n\n" + command
	if reason != "" {
		text += "\n\nReason: " + reason
	}

	return question("approve", "Codex · "+project, text), true
}

func sendCodexQuestion(ctx context.Context, input botcomm.MessageInput) (result, error) {
	c := newClient()
	if err := c.configure(); err != nil {
		return result{}, err
	}

	return c.wait(ctx, input, nil, 0, 30*time.Minute, 2*time.Second)
}
