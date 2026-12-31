package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	botcomm "github.com/botcomm/go-client"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const (
	commandMethod  = "item/commandExecution/requestApproval"
	questionMethod = "item/tool/requestUserInput"
	commandParams  = `{"threadId":"thread-1","turnId":"turn-1","itemId":"command","kind":"command","command":"go test ./...","cwd":"/work/BotComm","availableDecisions":["accept",{"acceptWithExecpolicyAmendment":{}},"cancel"]}`
	questionParams = `{"threadId":"thread-1","turnId":"turn-1","itemId":"question","questions":[{"id":"files","question":"Create the files?","options":[{"label":"Approve (Recommended)","description":"Create only the listed files."},{"label":"Deny"}]}]}`
)

func TestCodexRequests(t *testing.T) {
	for _, tc := range []struct {
		method, params, kind string
		reply                result
		want                 string
	}{
		{commandMethod, commandParams, "approval", result{Status: "approved"}, `{"decision":"accept"}`},
		{commandMethod, commandParams, "approval", result{Status: "rejected"}, `{"decision":"cancel"}`},
		{commandMethod, strings.Replace(commandParams, "cancel", "decline", 1), "approval", result{Status: "rejected"}, `{"decision":"decline"}`},
		{commandMethod, commandParams, "approval", result{Status: "expired"}, "null"},
		{questionMethod, questionParams, "approval", result{Status: "approved"}, `{"answers":{"files":{"answers":["Approve (Recommended)"]}}}`},
		{questionMethod, questionParams, "approval", result{Status: "rejected"}, `{"answers":{"files":{"answers":["Deny"]}}}`},
		{questionMethod, strings.Replace(questionParams, "Approve", "Skip", 1), "form", result{Status: "submitted", Answer: "custom"}, `{"answers":{"files":{"answers":["custom"]}}}`},
		{questionMethod, questionParams, "approval", result{Status: "cancelled"}, "null"},
	} {
		var req codexRequest
		if err := json.Unmarshal([]byte(tc.params), &req); err != nil {
			t.Fatal(err)
		}

		card, ok := req.card(tc.method, "/work/BotComm")
		if !ok || string(card.Kind) != tc.kind || card.Title != "Codex · BotComm" {
			t.Fatalf("unexpected card: %+v", card)
		}

		answer, err := json.Marshal(req.answer(tc.reply))
		if err != nil || string(answer) != tc.want {
			t.Fatalf("got %s, %v, want %s", answer, err, tc.want)
		}
	}
}

func TestCodexLocalOnly(t *testing.T) {
	for _, params := range []string{
		strings.Replace(commandParams, "go test", "cat ~/.env", 1),
		strings.Replace(commandParams, "accept", "acceptForSession", 1),
		strings.Replace(commandParams, `"kind":"command"`, `"kind":"humanCommand"`, 1),
		strings.Replace(commandParams, `"kind":"command"`, `"networkApprovalContext":{}`, 1),
		strings.Replace(commandParams, `"kind":"command"`, `"environmentId":"remote"`, 1),
		strings.Replace(commandParams, `"kind":"command"`, `"additionalPermissions":{}`, 1),
		strings.Replace(questionParams, `"id":"files"`, `"id":"files","isSecret":true`, 1),
		strings.Replace(questionParams, "listed files", "access token", 1),
		strings.Replace(questionParams, "Create the files?", strings.Repeat("x ", 700), 1),
		strings.Replace(questionParams, `"questions":[`, `"questions":[{},`, 1),
	} {
		var req codexRequest
		if err := json.Unmarshal([]byte(params), &req); err != nil {
			t.Fatal(err)
		}

		for _, method := range []string{commandMethod, questionMethod} {
			if _, ok := req.card(method, "/work/BotComm"); ok {
				t.Fatal("unexpected forwarding", params)
			}
		}
	}
}

func TestCodexTurnLock(t *testing.T) {
	event := codexEvent{Event: "UserPromptSubmit", Session: "thread-1", Turn: "turn-1", Cwd: "/work/BotComm"}
	other := codexEvent{Session: "thread-1", Turn: "turn-2"}
	if os.Getenv("BOTCOMM_TEST_WATCHER") == "1" {
		data, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}

		if err := codexWatch(context.Background(), bytes.NewReader(data)); err != nil {
			t.Fatal("duplicate watcher did not exit quietly", err)
		}

		// Exit without cleanup to simulate a watcher that was killed.
		if release, err := lockCodexTurn(other); err != nil || release == nil {
			t.Fatal("blocked a different turn", err)
		}

		return
	}

	codexTestEvent(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	release, err := lockCodexTurn(event)
	if err != nil || release == nil {
		t.Fatal("could not lock turn", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	t.Setenv("BOTCOMM_TEST_WATCHER", "1")
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCodexTurnLock$")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("second watcher: %v: %s", err, output)
	}

	second, err := lockCodexTurn(codexEvent{Session: "thread-2", Turn: event.Turn})
	if err != nil || second == nil {
		t.Fatal("blocked a different session", err)
	}

	second()
	release()
	for _, turn := range []codexEvent{event, other} {
		release, err := lockCodexTurn(turn)
		if err != nil || release == nil {
			t.Fatal("could not restart watcher", err)
		}

		release()
	}
}

func TestCodexTurnHandoff(t *testing.T) {
	event := codexTestEvent(t)
	event.Turn = "turn-1"

	var active sync.Mutex
	var workers sync.WaitGroup
	for range 8 {
		workers.Add(1)

		go func() {
			defer workers.Done()

			for range 100 {
				release, err := lockCodexTurn(event)
				if err != nil {
					t.Error(err)

					return
				}

				if release == nil {
					continue
				}

				if !active.TryLock() {
					release()
					t.Error("two watchers acquired the same turn")

					return
				}

				runtime.Gosched()
				active.Unlock()
				release()
			}
		}()
	}

	workers.Wait()
}

func TestWatchTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	waiting := make(chan struct{})
	cancelled := make(chan struct{})
	done := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			done <- err

			return
		}

		defer conn.CloseNow()

		event := codexEvent{Session: "thread-1", Turn: "turn-1", Cwd: "/work/BotComm"}
		done <- watchTurn(ctx, conn, event, 50*time.Millisecond, func(ctx context.Context, input botcomm.MessageInput) (result, error) {
			if strings.Contains(input.Card.Summary, "Create the files?") {
				if input.IdempotencyKey != codexKey(event.Session, event.Turn, "question", questionMethod, `"request-5"`) {
					t.Error("unexpected question key")
				}

				return result{Status: "approved"}, nil
			}

			if input.IdempotencyKey != codexKey(event.Session, event.Turn, "command", commandMethod, "4") {
				t.Error("unexpected command key")
			}

			close(waiting)
			<-ctx.Done()
			close(cancelled)

			return result{Status: "approved"}, nil
		})
	}))
	defer server.Close()

	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}

	defer conn.CloseNow()

	send := func(id, method, params string) {
		t.Helper()

		msg := map[string]any{"method": method, "params": json.RawMessage(params)}
		if id != "" {
			msg["id"] = json.RawMessage(id)
		}

		if err := wsjson.Write(ctx, conn, msg); err != nil {
			t.Fatal(err)
		}
	}

	send("1", commandMethod, commandParams)
	send("", "serverRequest/resolved", `{"threadId":"thread-1","requestId":1}`)
	send("2", questionMethod, strings.Replace(questionParams, "thread-1", "thread-2", 1))
	send("3", questionMethod, strings.Replace(questionParams, "turn-1", "turn-2", 1))
	send("4", commandMethod, commandParams)
	send("4", commandMethod, commandParams)
	select {
	case <-waiting:
	case <-ctx.Done():
		t.Fatal("did not forward unanswered command")
	}

	send("", "serverRequest/resolved", `{"threadId":"thread-1","requestId":4}`)
	select {
	case <-cancelled:
	case <-ctx.Done():
		t.Fatal("did not cancel remote card")
	}

	start := time.Now()
	send(`"request-5"`, questionMethod, questionParams)

	var reply codexMessage
	if err := wsjson.Read(ctx, conn, &reply); err != nil {
		t.Fatal(err)
	}

	if time.Since(start) < 50*time.Millisecond || string(reply.ID) != `"request-5"` ||
		string(reply.Result) != `{"answers":{"files":{"answers":["Approve (Recommended)"]}}}` {
		t.Fatalf("unexpected early or mismatched response %s %s", reply.ID, reply.Result)
	}

	send("", "turn/completed", `{"threadId":"thread-1","turn":{"id":"turn-1"}}`)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
