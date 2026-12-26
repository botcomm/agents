package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
)

func configPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}

	return filepath.Join(dir, "botcomm", "agents.json"), nil
}

func (c *client) configure() error {
	c.session = os.Getenv("BOTCOMM_AGENTS_SESSION_ID")
	c.ID = os.Getenv("BOTCOMM_AGENTS_CLIENT_ID")
	c.Secret = os.Getenv("BOTCOMM_AGENTS_CLIENT_SECRET")

	if c.ID == "" && c.Secret == "" && c.session == "" {
		c.session = os.Getenv("BOTCOMM_SESSION_ID")
		c.ID = os.Getenv("BOTCOMM_CLIENT_ID")
		c.Secret = os.Getenv("BOTCOMM_CLIENT_SECRET")
	}

	if c.ID == "" && c.Secret == "" {
		path, err := configPath()
		if err != nil {
			return err
		}

		data, err := os.ReadFile(path)
		if err == nil {
			if err := json.Unmarshal(data, &c.credentials); err != nil {
				return err
			}
		} else if !os.IsNotExist(err) {
			return err
		}
	}

	if c.ID == "" || c.Secret == "" {
		return errors.New("run botcomm-agent create or set BOTCOMM_AGENTS_CLIENT_ID and BOTCOMM_AGENTS_CLIENT_SECRET")
	}

	return nil
}

func (c *client) create(ctx context.Context, email, handle, path string, input io.Reader) error {
	if !regexp.MustCompile("^[a-z0-9][a-z0-9_-]{2,31}$").MatchString(handle) {
		return errors.New("use a 3-32 character lowercase handle starting with a letter or digit")
	}

	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}

	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("credentials already exist at %s", path)
	} else if !os.IsNotExist(err) {
		return err
	}

	if err := c.request(ctx, c.auth+"/otp", map[string]string{"email": email}, nil, ""); err != nil {
		return err
	}

	fmt.Fprint(os.Stderr, "Enter the code from BotComm: ")

	var code string
	if _, err := fmt.Fscanln(input, &code); err != nil {
		return err
	}

	var grant struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}

	form := url.Values{"grant_type": {"otp"}, "email": {email}, "code": {code}}
	if err := c.request(ctx, c.auth+"/token", form, &grant, ""); err != nil {
		return err
	}

	if grant.AccessToken == "" || grant.RefreshToken == "" {
		return errors.New("invalid sign-in response")
	}

	defer func() {
		form := url.Values{"refresh_token": {grant.RefreshToken}}
		if err := c.request(context.WithoutCancel(ctx), c.auth+"/revoke", form, nil, ""); err != nil {
			fmt.Fprintln(os.Stderr, "Could not revoke setup session:", err)
		}
	}()

	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}

	saved := false

	defer func() {
		_ = file.Close()

		if !saved {
			_ = os.Remove(path)
		}
	}()

	body := map[string]any{
		"name": "Agents", "handle": handle, "inputMode": "none",
		"isPublic": false, "allowMultipleChats": true,
	}

	var bot credentials
	if err := c.request(ctx, c.api+"/bot", body, &bot, grant.AccessToken); err != nil {
		return fmt.Errorf("create @%s: %w", handle, err)
	}

	if bot.ID == "" || bot.Secret == "" {
		return errors.New("missing credentials, rotate them in BotComm")
	}

	if err := json.NewEncoder(file).Encode(bot); err != nil {
		return fmt.Errorf("bot created, rotate its credentials in BotComm: %w", err)
	}

	if err := file.Sync(); err != nil {
		return fmt.Errorf("bot created, rotate its credentials in BotComm: %w", err)
	}

	saved = true
	fmt.Printf("Created @%s. Saved bot credentials to %s\n", handle, path)

	return nil
}
