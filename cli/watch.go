package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	botcomm "github.com/botcomm/go-client"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/gofrs/flock"
)

type codexMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

type codexRequest struct {
	ThreadID  string          `json:"threadId"`
	TurnID    string          `json:"turnId"`
	ItemID    string          `json:"itemId"`
	RequestID json.RawMessage `json:"requestId"`
	Turn      struct {
		ID string `json:"id"`
	} `json:"turn"`
	Kind        string            `json:"kind"`
	Command     string            `json:"command"`
	Reason      string            `json:"reason"`
	Cwd         string            `json:"cwd"`
	Environment string            `json:"environmentId"`
	Network     json.RawMessage   `json:"networkApprovalContext"`
	Permissions json.RawMessage   `json:"additionalPermissions"`
	Decisions   []json.RawMessage `json:"availableDecisions"`
	Questions   []struct {
		ID       string `json:"id"`
		Question string `json:"question"`
		Secret   bool   `json:"isSecret"`
		Options  []struct {
			Label       string `json:"label"`
			Description string `json:"description"`
		} `json:"options"`
	} `json:"questions"`
}

func codexKey(parts ...string) string {
	data, _ := json.Marshal(parts)

	return fmt.Sprintf("codex-%x", sha256.Sum256(data))
}

func lockCodexTurn(event codexEvent) (func(), error) {
	dir, err := codexCacheDir()
	if err != nil {
		return nil, err
	}

	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}

	// Serialize opening and removing turn locks so a new watcher cannot lock an unlinked file.
	guard := flock.New(filepath.Join(dir, "watchers.lock"), flock.SetPermissions(0600))
	if err := guard.Lock(); err != nil {
		return nil, err
	}

	defer guard.Close()

	path := filepath.Join(dir, codexKey(event.Session, event.Turn)+".lock")
	lock := flock.New(path, flock.SetPermissions(0600))
	locked, err := lock.TryLock()
	if err != nil || !locked {
		return nil, err
	}

	return func() {
		err := guard.Lock()
		_ = lock.Close()
		if err == nil {
			_ = os.Remove(path)
			_ = guard.Close()
		}
	}, nil
}

func codexWatch(ctx context.Context, input io.Reader) error {
	var event codexEvent
	if err := json.NewDecoder(input).Decode(&event); err != nil {
		return err
	}

	if event.Event != "UserPromptSubmit" || event.Agent != "" || event.Turn == "" || event.Cwd == "" ||
		strings.HasPrefix(strings.TrimSpace(event.Prompt), "$botcomm") {
		return nil
	}

	// The synchronous hook owns mode changes. This hook only reads the session setting.
	event.Event = ""
	event.Prompt = ""

	cfg, err := codexSettings(event)
	if err != nil || cfg.Mode != "fallback" || cfg.Delay < 1 || cfg.Delay > 600 {
		return err
	}

	release, err := lockCodexTurn(event)
	if err != nil || release == nil {
		return err
	}

	defer release()

	home := os.Getenv("CODEX_HOME")
	if home == "" {
		dir, err := os.UserHomeDir()
		if err != nil {
			return err
		}

		home = filepath.Join(dir, ".codex")
	}

	socket := filepath.Join(home, "app-server-control", "app-server-control.sock")
	conn, err := connectCodex(ctx, socket, event.Session)
	if err != nil {
		return err
	}

	defer conn.CloseNow()

	return watchTurn(ctx, conn, event, time.Duration(cfg.Delay)*time.Second, sendCodexQuestion)
}

func connectCodex(ctx context.Context, socket, session string) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}

	conn, _, err := websocket.Dial(ctx, "ws://localhost/", &websocket.DialOptions{HTTPClient: &http.Client{Transport: transport}})
	if err != nil {
		return nil, errors.New("Codex local app server unavailable")
	}

	conn.SetReadLimit(8 << 20)

	if err := subscribeCodex(ctx, conn, session); err != nil {
		conn.CloseNow()

		return nil, err
	}

	return conn, nil
}

func subscribeCodex(ctx context.Context, conn *websocket.Conn, session string) error {
	init := map[string]any{
		"clientInfo": map[string]string{"name": "botcomm-agent", "version": "1"},
		"capabilities": map[string]any{
			"experimentalApi":           true,
			"optOutNotificationMethods": []string{"item/agentMessage/delta", "item/commandExecution/outputDelta", "turn/diff/updated"},
		},
	}

	if _, err := codexCall(ctx, conn, "initialize", init); err != nil {
		return err
	}

	if err := wsjson.Write(ctx, conn, map[string]string{"method": "initialized"}); err != nil {
		return err
	}

	// UserPromptSubmit can run before the daemon marks the turn active.
	for {
		status, err := codexCall(ctx, conn, "thread/read", map[string]any{"threadId": session, "includeTurns": false})
		if err != nil {
			return err
		}

		if status == "active" {
			break
		}

		if status != "idle" {
			return errors.New("Codex thread is unavailable")
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}

	status, err := codexCall(ctx, conn, "thread/resume", map[string]any{"threadId": session, "excludeTurns": true})
	if err != nil {
		return err
	}

	if status != "active" {
		return errors.New("Codex thread is no longer active")
	}

	return nil
}

func codexCall(ctx context.Context, conn *websocket.Conn, method string, params map[string]any) (string, error) {
	id := "botcomm-" + method
	if err := wsjson.Write(ctx, conn, map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return "", err
	}

	for {
		var msg codexMessage
		if err := wsjson.Read(ctx, conn, &msg); err != nil {
			return "", err
		}

		if string(msg.ID) != `"`+id+`"` {
			continue
		}

		if msg.Error != nil || msg.Result == nil {
			return "", errors.New("Codex subscription failed")
		}

		if method == "initialize" {
			return "", nil
		}

		var response struct {
			Thread struct {
				ID     string `json:"id"`
				Status struct {
					Type string `json:"type"`
				} `json:"status"`
			} `json:"thread"`
		}
		if json.Unmarshal(msg.Result, &response) != nil || response.Thread.ID != params["threadId"] {
			return "", errors.New("unexpected Codex thread")
		}

		return response.Thread.Status.Type, nil
	}
}

func watchTurn(ctx context.Context, conn *websocket.Conn, event codexEvent, delay time.Duration, ask codexQuestion) error {
	ctx, stop := context.WithCancel(ctx)

	var workers sync.WaitGroup
	defer workers.Wait()
	defer stop()

	pending := make(map[string]context.CancelFunc)
	for {
		var msg codexMessage
		if err := wsjson.Read(ctx, conn, &msg); err != nil {
			return err
		}

		switch msg.Method {
		case "turn/completed", "serverRequest/resolved", "item/commandExecution/requestApproval", "item/tool/requestUserInput":
		default:
			continue
		}

		var req codexRequest
		if json.Unmarshal(msg.Params, &req) != nil || req.ThreadID != event.Session {
			continue
		}

		if msg.Method == "turn/completed" && req.Turn.ID == event.Turn {
			return nil
		}

		if msg.Method == "serverRequest/resolved" {
			id := string(req.RequestID)
			if cancel := pending[id]; cancel != nil {
				cancel()
				delete(pending, id)
			}

			continue
		}

		id := string(msg.ID)
		if req.TurnID != event.Turn || req.ItemID == "" || id == "" || id == "null" || pending[id] != nil {
			continue
		}

		card, ok := req.card(msg.Method, event.Cwd)
		if !ok {
			continue
		}

		requestCtx, cancel := context.WithCancel(ctx)
		pending[id] = cancel
		workers.Add(1)

		go func() {
			defer workers.Done()
			defer cancel()

			select {
			case <-requestCtx.Done():
				return
			case <-time.After(delay):
			}

			reply, err := ask(requestCtx, botcomm.MessageInput{
				Card:           &card,
				IdempotencyKey: codexKey(req.ThreadID, req.TurnID, req.ItemID, msg.Method, id),
			})
			if err != nil || requestCtx.Err() != nil {
				return
			}

			if answer := req.answer(reply); answer != nil {
				if err := wsjson.Write(ctx, conn, map[string]any{"id": msg.ID, "result": answer}); err != nil {
					stop()
				}
			}
		}()
	}
}

func (req codexRequest) card(method, cwd string) (botcomm.AgentCard, bool) {
	if method == "item/commandExecution/requestApproval" {
		if len(req.Questions) != 0 || req.Kind != "" && req.Kind != "command" || req.Environment != "" && req.Environment != "local" ||
			req.Network != nil && string(req.Network) != "null" || req.Permissions != nil && string(req.Permissions) != "null" ||
			!req.allows("accept") || !req.allows("decline") && !req.allows("cancel") {
			return botcomm.AgentCard{}, false
		}

		return commandCard(req.Cwd, req.Command, req.Reason)
	}

	project := filepath.Base(cwd)
	if method != "item/tool/requestUserInput" || len(req.Questions) != 1 || localOnly(project) {
		return botcomm.AgentCard{}, false
	}

	q := req.Questions[0]
	if q.Secret || q.ID == "" || strings.TrimSpace(q.Question) == "" || localOnly(q.Question) {
		return botcomm.AgentCard{}, false
	}

	text := q.Question
	for _, option := range q.Options {
		if localOnly(option.Label) || localOnly(option.Description) {
			return botcomm.AgentCard{}, false
		}

		text += "\n\n" + option.Label
		if option.Description != "" {
			text += " — " + option.Description
		}
	}

	if len(text) > 1200 {
		return botcomm.AgentCard{}, false
	}

	kind := "ask"
	if req.choice("Approve") != "" && req.choice("Deny") != "" {
		kind = "approve"
	}

	return question(kind, "Codex · "+project, text), true
}

func (req codexRequest) allows(decision string) bool {
	return slices.ContainsFunc(req.Decisions, func(value json.RawMessage) bool {
		return string(value) == `"`+decision+`"`
	})
}

func (req codexRequest) choice(label string) string {
	if len(req.Questions) == 1 && len(req.Questions[0].Options) == 2 {
		for _, option := range req.Questions[0].Options {
			if strings.TrimSuffix(option.Label, " (Recommended)") == label {
				return option.Label
			}
		}
	}

	return ""
}

func (req codexRequest) answer(reply result) any {
	if len(req.Questions) == 0 {
		switch reply.Status {
		case "approved":
			return map[string]string{"decision": "accept"}
		case "rejected":
			if req.allows("decline") {
				return map[string]string{"decision": "decline"}
			}

			return map[string]string{"decision": "cancel"}
		}

		return nil
	}

	var text string
	switch reply.Status {
	case "approved":
		text = req.choice("Approve")
	case "rejected":
		text = req.choice("Deny")
	case "submitted":
		text = reply.Answer
	}

	if strings.TrimSpace(text) == "" {
		return nil
	}

	return map[string]any{"answers": map[string]any{req.Questions[0].ID: map[string][]string{"answers": {text}}}}
}
