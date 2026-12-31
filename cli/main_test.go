package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	botcomm "github.com/botcomm/go-client"
)

func testClient(t *testing.T, handler http.HandlerFunc) *client {
	t.Helper()

	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	c := newClient()
	c.api, c.auth = server.URL, server.URL

	return c
}

func TestGlobalSettings(t *testing.T) {
	for _, tc := range []struct {
		mode, delay, cmd string
		want             time.Duration
		blocked          bool
	}{
		{"", "", "notify", 0, true},
		{"off", "", "approve", 0, true},
		{"notify", "", "ask", 0, true},
		{"notify", "", "approve", 0, true},
		{"notify", "", "notify", 0, false},
		{"immediate", "90", "approve", 0, false},
		{"immediate", "", "notify", 0, false},
		{"fallback", "", "approve", time.Minute, false},
		{"fallback", "120", "ask", 2 * time.Minute, false},
		{"fallback", "120", "notify", 0, true},
		{"fallback", "0", "ask", 0, true},
		{"fallback", "-1", "ask", 0, true},
		{"fallback", "60s", "ask", 0, true},
		{"fallback", "9223372037", "ask", 0, true},
		{"unknown", "30", "notify", 0, true},
	} {
		t.Run(tc.mode+"/"+tc.delay+"/"+tc.cmd, func(t *testing.T) {
			t.Setenv("BOTCOMM_AGENTS_MODE", tc.mode)
			t.Setenv("BOTCOMM_AGENTS_DELAY", tc.delay)

			cfg, err := globalSettings()
			var delay time.Duration
			if err == nil {
				delay, err = cfg.delayFor(tc.cmd)
			}

			if (err != nil) != tc.blocked || delay != tc.want {
				t.Fatalf("got %s, %v", delay, err)
			}
		})
	}
}

func TestConfigure(t *testing.T) {
	t.Setenv("BOTCOMM_CLIENT_ID", "other")
	t.Setenv("BOTCOMM_CLIENT_SECRET", "other-secret")
	t.Setenv("BOTCOMM_SESSION_ID", "other-chat")

	for _, tc := range []struct {
		name, id, secret, session       string
		wantID, wantSecret, wantSession string
	}{
		{"agent chat", "agents", "secret", "chat", "agents", "secret", "chat"},
		{"owner chat", "agents", "secret", "", "agents", "secret", ""},
		{"legacy", "", "", "", "other", "other-secret", "other-chat"},
		{"missing secret", "agents", "", "", "", "", ""},
		{"missing ID", "", "secret", "", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BOTCOMM_AGENTS_CLIENT_ID", tc.id)
			t.Setenv("BOTCOMM_AGENTS_CLIENT_SECRET", tc.secret)
			t.Setenv("BOTCOMM_AGENTS_SESSION_ID", tc.session)

			c := newClient()
			err := c.configure()
			if tc.wantID == "" {
				if err == nil {
					t.Fatal("accepted incomplete agent credentials")
				}

				return
			}

			if err != nil || c.ID != tc.wantID || c.Secret != tc.wantSecret || c.session != tc.wantSession {
				t.Fatal("unexpected bot credentials or destination", err)
			}
		})
	}
}

func TestCreate(t *testing.T) {
	revoked := make(chan bool, 1)
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/otp":
			var body map[string]string
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["email"] != "owner@example.com" {
				t.Error("missing email")
			}
		case "/token":
			if r.FormValue("grant_type") != "otp" || r.FormValue("code") != "123456" {
				t.Error("invalid grant")
			}

			fmt.Fprint(w, `{"access_token":"user","refresh_token":"refresh"}`)
		case "/bot":
			var body struct {
				Name               string `json:"name"`
				Handle             string `json:"handle"`
				InputMode          string `json:"inputMode"`
				Public             bool   `json:"isPublic"`
				AllowMultipleChats bool   `json:"allowMultipleChats"`
			}

			if json.NewDecoder(r.Body).Decode(&body) != nil || r.Header.Get("Authorization") != "Bearer user" ||
				body.Name != "Agents" || body.Handle != "my-agents" || body.Public || body.InputMode != "none" || !body.AllowMultipleChats {
				t.Error("invalid bot settings")
			}

			fmt.Fprint(w, `{"clientID":"bot","clientSecret":"secret"}`)
		case "/revoke":
			revoked <- r.FormValue("refresh_token") == "refresh"
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	})

	path := filepath.Join(t.TempDir(), "credentials.json")
	if err := c.create(context.Background(), "owner@example.com", "my-agents", path, strings.NewReader("123456\n")); err != nil {
		t.Fatal(err)
	}

	if len(revoked) != 1 || !<-revoked {
		t.Fatal("setup grant not revoked")
	}

	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("private credentials: %v, %v", info, err)
	}

	data, err := os.ReadFile(path)
	if err != nil || strings.TrimSpace(string(data)) != `{"clientID":"bot","clientSecret":"secret"}` {
		t.Fatal("unexpected saved credentials", err)
	}

	if err := c.create(context.Background(), "owner@example.com", "my-agents", path, nil); err == nil {
		t.Fatal("overwrote credentials")
	}
}

func TestNotify(t *testing.T) {
	for _, session := range []string{"", "chat"} {
		c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			id, secret, ok := r.BasicAuth()
			if !ok || id != "bot" || secret != "secret" || r.Method != http.MethodPost ||
				r.URL.Path != "/message" || r.Header.Get("Idempotency-Key") != "" {
				t.Error("unexpected request")
			}

			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["broadcast"] != nil || body["content"] != "Done" ||
				body["subject"] != "Codex" || session == "" && body["sessionID"] != nil || session != "" && body["sessionID"] != session {
				t.Error("invalid notification", body)
			}

			fmt.Fprint(w, `{"id":"note","sessionID":"chat"}`)
		})
		c.ID, c.Secret, c.session = "bot", "secret", session

		if _, err := c.send(context.Background(), botcomm.MessageInput{Content: "Done", Subject: "Codex"}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLocalOnly(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("contacted BotComm before fallback")
	})

	for _, status := range []string{"approved", "rejected", "cancelled"} {
		local := make(chan result, 1)
		local <- result{Status: status}

		card := question("approve", "Codex", "Continue?")
		got, err := c.wait(context.Background(), botcomm.MessageInput{Card: &card}, local, time.Minute, time.Minute, time.Second)
		if err != nil || got.Status != status {
			t.Fatalf("got %+v, %v", got, err)
		}
	}
}

func TestResponses(t *testing.T) {
	for _, tc := range []struct {
		name, cmd, status, local, want string
	}{
		{"approved", "approve", "approved", "", "approved"},
		{"denied", "approve", "rejected", "", "rejected"},
		{"expired", "approve", "expired", "", "expired"},
		{"cancelled", "approve", "cancelled", "", "cancelled"},
		{"form", "ask", "submitted", "", "submitted"},
		{"wrong reply", "ask", "submitted", "", ""},
		{"wrong chat", "approve", "approved", "", ""},
		{"invalid status", "ask", "approved", "", ""},
		{"already answered", "approve", "approved", "", ""},
		{"local after delay", "approve", "pending", "approved", "approved"},
		{"remote won race", "approve", "rejected", "approved", "rejected"},
		{"interrupt", "approve", "pending", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()

			card := question(tc.cmd, "Pi", "Proceed?")
			local := make(chan result, 1)
			cancelled := make(chan bool, 1)
			start := time.Now()

			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				msg := botcomm.Message{ID: "question", SessionID: "chat"}
				if r.URL.Path != "/message" && r.Header.Get("Idempotency-Key") != "" {
					t.Error("unexpected idempotency key on", r.URL.Path)
				}

				switch r.URL.Path {
				case "/token":
					if time.Since(start) < time.Millisecond || r.FormValue("grant_type") != "client_credentials" || r.FormValue("client_secret") != "secret" {
						t.Error("unexpected grant")
					}

					fmt.Fprint(w, `{"access_token":"access","expires_in":900}`)

					return
				case "/message":
					if r.Header.Get("Idempotency-Key") != "codex-test" || json.NewDecoder(r.Body).Decode(&msg) != nil ||
						msg.Card == nil || msg.Card.Kind != card.Kind ||
						msg.Card.ExpiresTS == nil || !msg.Card.ExpiresTS.After(start) {
						t.Error("invalid question")
						w.WriteHeader(400)

						return
					}

					msg.Card.Status, msg.Card.Revision = "pending", 1
					if tc.name == "already answered" {
						msg.Card.Status, msg.Card.Revision = "approved", 2
					}

					if tc.local != "" {
						local <- result{Status: tc.local}
					}
				case "/session/chat/message/question":
					if r.Header.Get("Authorization") != "Bearer access" {
						t.Error("missing access token")
					}

					msg.Card = &botcomm.AgentCard{Kind: card.Kind, Status: tc.status, AnswerID: "response"}
					if tc.name == "wrong chat" {
						msg.SessionID = "elsewhere"
					}

					if r.Method == http.MethodPost {
						var change botcomm.MessageUpdate
						if json.NewDecoder(r.Body).Decode(&change) != nil || change.Card == nil || change.Card.Status != "cancelled" || change.Card.Revision != 1 {
							t.Error("invalid cancellation")
						}

						cancelled <- true

						if tc.status != "pending" {
							w.WriteHeader(http.StatusConflict)

							return
						}

						msg.Card.Status = "cancelled"
					} else if tc.name == "interrupt" {
						cancel()
					}
				case "/session/chat/message/response":
					msg.ID, msg.ReplyTo, msg.Value = "response", "question", "submit"
					msg.Fields = map[string]any{"answer": "example"}

					if tc.name == "wrong reply" {
						msg.ReplyTo = "another"
					}
				default:
					t.Errorf("unexpected request %s", r.URL)
				}

				_ = json.NewEncoder(w).Encode(msg)
			})
			c.ID, c.Secret = "bot", "secret"

			input := botcomm.MessageInput{Card: &card, IdempotencyKey: "codex-test"}
			got, err := c.wait(ctx, input, local, time.Millisecond, time.Minute, 5*time.Millisecond)
			if got.Status != tc.want || (err == nil) != (tc.want != "") || got.Status == "submitted" && got.Answer != "example" {
				t.Fatalf("got %+v, %v", got, err)
			}

			if tc.name == "interrupt" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}

			if (tc.local != "" || tc.name == "interrupt") && len(cancelled) != 1 {
				t.Error("missing cancellation")
			}
		})
	}
}
