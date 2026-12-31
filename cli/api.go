package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	botcomm "github.com/botcomm/go-client"
)

type credentials struct {
	ID     string `json:"clientID"`
	Secret string `json:"clientSecret"`
}

type client struct {
	api, auth string
	http      *http.Client
	credentials
	session string
	token   string
	renew   time.Time
}

type directMessage struct {
	SessionID string `json:"sessionID,omitempty"`
	botcomm.MessageInput
}

func newClient() *client {
	return &client{
		api:  "https://api.botcomm.app",
		auth: "https://oauth.botcomm.app",
		http: &http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

var errConflict = errors.New("conflict")

func (c *client) request(ctx context.Context, endpoint string, input, output any, token string) error {
	var body io.Reader

	method := http.MethodGet
	contentType := "application/json"

	if input != nil {
		method = http.MethodPost

		if form, ok := input.(url.Values); ok {
			body = strings.NewReader(form.Encode())
			contentType = "application/x-www-form-urlencoded"
		} else {
			data, err := json.Marshal(input)
			if err != nil {
				return err
			}

			body = bytes.NewReader(data)
		}
	}

	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return err
	}

	req.Header.Set("Content-Type", contentType)

	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	} else if endpoint == c.api+"/message" {
		req.SetBasicAuth(c.ID, c.Secret)
		if msg, ok := input.(directMessage); ok && msg.IdempotencyKey != "" {
			req.Header.Set("Idempotency-Key", msg.IdempotencyKey)
		}
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}

	defer resp.Body.Close()

	if resp.StatusCode == http.StatusConflict {
		return errConflict
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: %s", method, req.URL.Path, resp.Status)
	}

	if output != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(output)
	}

	return nil
}

func (c *client) authorize(ctx context.Context) error {
	if c.token != "" && time.Now().Before(c.renew) {
		return nil
	}

	var grant struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}

	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {c.ID},
		"client_secret": {c.Secret},
	}
	if err := c.request(ctx, c.auth+"/token", form, &grant, ""); err != nil {
		return err
	}

	if grant.AccessToken == "" || grant.ExpiresIn <= 0 {
		return errors.New("invalid bot token response")
	}

	c.token = grant.AccessToken
	c.renew = time.Now().Add(time.Duration(grant.ExpiresIn)*time.Second - time.Minute)

	return nil
}

func (c *client) send(ctx context.Context, input botcomm.MessageInput) (*botcomm.Message, error) {
	input.TS = time.Now()
	body := directMessage{c.session, input}

	var msg botcomm.Message
	if err := c.request(ctx, c.api+"/message", body, &msg, ""); err != nil {
		return nil, err
	}

	if msg.ID == "" || msg.SessionID == "" || c.session != "" && msg.SessionID != c.session {
		return nil, errors.New("unexpected BotComm message")
	}

	return &msg, nil
}

func (c *client) message(ctx context.Context, session, id string, update *botcomm.CardUpdate) (*botcomm.Message, error) {
	if err := c.authorize(ctx); err != nil {
		return nil, err
	}

	var input any
	if update != nil {
		input = botcomm.MessageUpdate{Card: update}
	}

	var msg botcomm.Message

	path := "/session/" + url.PathEscape(session) + "/message/" + url.PathEscape(id)
	if err := c.request(ctx, c.api+path, input, &msg, c.token); err != nil {
		return nil, err
	}

	if msg.ID != id || msg.SessionID != session {
		return nil, errors.New("unexpected BotComm reply")
	}

	return &msg, nil
}
