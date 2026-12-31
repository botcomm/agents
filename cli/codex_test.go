package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	botcomm "github.com/botcomm/go-client"
)

const testCommand = "cd core && time GORACE=atexit_sleep_ms=0 go test -race -p 1 -count=1 ./... && time go test -race -p 1 -count=1 ./..."

func codexTestEvent(t *testing.T) codexEvent {
	t.Helper()

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", home)
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("BOTCOMM_AGENTS_MODE", "fallback")
	t.Setenv("BOTCOMM_AGENTS_DELAY", "30")

	event := codexEvent{Event: "PermissionRequest", Session: "thread-1", Tool: "Bash", Cwd: "/work/BotComm"}
	event.Input.Command = testCommand
	event.Input.Description = "May I use the Go build cache for two warm runs to compare race-test timings with and without the exit delay?"

	return event
}

func callHook(t *testing.T, event codexEvent, approve codexQuestion) string {
	t.Helper()

	data, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := codexHook(context.Background(), bytes.NewReader(data), &out, approve); err != nil {
		t.Fatal(err)
	}

	if out.Len() == 0 {
		return ""
	}

	var response struct {
		Output struct {
			Event    string            `json:"hookEventName"`
			Decision map[string]string `json:"decision"`
		} `json:"hookSpecificOutput"`
	}

	if err := json.Unmarshal(out.Bytes(), &response); err != nil {
		t.Fatal(err)
	}

	if response.Output.Event != "PermissionRequest" || response.Output.Decision["behavior"] == "" {
		t.Fatal("invalid Codex response", out.String())
	}

	return response.Output.Decision["behavior"]
}

func TestCodexApproval(t *testing.T) {
	event := codexTestEvent(t)
	t.Setenv("BOTCOMM_AGENTS_MODE", "immediate")

	for _, tc := range []struct {
		status string
		err    error
		want   string
	}{
		{"approved", nil, "allow"},
		{"rejected", nil, "deny"},
		{"cancelled", nil, "deny"},
		{"expired", nil, "deny"},
		{"submitted", nil, "deny"},
		{"approved", context.DeadlineExceeded, "deny"},
		{"", errors.New("offline"), "deny"},
	} {
		got := callHook(t, event, func(_ context.Context, input botcomm.MessageInput) (result, error) {
			card := input.Card
			if input.IdempotencyKey != "" || card == nil || card.Kind != "approval" || card.Title != "Codex · BotComm" ||
				!strings.Contains(card.Summary, testCommand) || !strings.Contains(card.Summary, event.Input.Description) {
				t.Fatalf("unexpected card %+v", card)
			}

			return result{Status: tc.status}, tc.err
		})
		if got != tc.want {
			t.Fatalf("status %q, error %v: got %q", tc.status, tc.err, got)
		}
	}
}

func TestCodexNativePrompt(t *testing.T) {
	event := codexTestEvent(t)
	t.Setenv("BOTCOMM_AGENTS_MODE", "immediate")

	for _, cmd := range []string{"", "git push\necho ok", "echo $API_KEY", "cat ~/.env", "botcomm-agent notify done",
		"curl https://example.com", "echo \u202eunsafe", "cat /Users/owner/data", strings.Repeat("x ", 700)} {
		event.Input.Command = cmd
		if callHook(t, event, nil) != "" {
			t.Fatal("expected native prompt")
		}
	}

	event.Input.Command = testCommand
	event.Input.Description = "Use token ABC"
	if callHook(t, event, nil) != "" {
		t.Fatal("forwarded sensitive description")
	}

	event.Input.Description = ""
	event.Tool = "apply_patch"
	if callHook(t, event, nil) != "" {
		t.Fatal("unexpected tool")
	}

	event.Tool = "Bash"
	for _, mode := range []string{"", "off", "notify", "fallback"} {
		t.Setenv("BOTCOMM_AGENTS_MODE", mode)

		if callHook(t, event, nil) != "" {
			t.Fatal("unexpected decision in mode", mode)
		}
	}
}

func TestCodexOverrides(t *testing.T) {
	event := codexTestEvent(t)
	prompt := codexEvent{Event: "UserPromptSubmit", Session: event.Session}
	for _, tc := range []struct {
		input string
		want  string
		delay time.Duration
	}{
		{"$botcomm off", "", 0},
		{"ordinary prompt", "", 0},
		{"$botcomm notify", "", 0},
		{"$botcomm immediate", "deny", 0},
		{"$botcomm fallback 120s", "", 2 * time.Minute},
		{"$botcomm only notify on failure", "", 0},
	} {
		prompt.Prompt = tc.input
		if callHook(t, prompt, nil) != "" {
			t.Fatal("unexpected output for user input")
		}

		cfg, err := codexSettings(event)
		if err != nil || time.Duration(cfg.Delay)*time.Second != tc.delay {
			t.Fatalf("got settings %+v for %s: %v", cfg, tc.input, err)
		}

		got := callHook(t, event, func(_ context.Context, _ botcomm.MessageInput) (result, error) {
			return result{Status: "rejected"}, nil
		})
		if got != tc.want {
			t.Fatalf("got %q for %s", got, tc.input)
		}
	}

	event.Session = "thread-2"
	cfg, err := codexSettings(event)
	if err != nil || cfg.Mode != "fallback" || cfg.Delay != 30 {
		t.Fatal("override leaked across sessions", err)
	}

	event.Session = "../unsafe"
	if _, err := codexSettings(event); err == nil {
		t.Fatal("invalid session accepted")
	}
}
