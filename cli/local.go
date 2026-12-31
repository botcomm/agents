package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	botcomm "github.com/botcomm/go-client"
)

func (c *client) ask(ctx context.Context, card botcomm.AgentCard, delay, timeout time.Duration, stdin bool) (result, error) {
	ctx, cancel := context.WithCancel(ctx)

	var local <-chan result
	if delay > 0 {
		local = prompt(ctx, card, stdin)
	}

	reply, err := c.wait(ctx, botcomm.MessageInput{Card: &card}, local, delay, timeout, 2*time.Second)
	cancel()

	if local != nil && !stdin {
		for range local {
		}
	}

	return reply, err
}

func prompt(ctx context.Context, card botcomm.AgentCard, stdin bool) <-chan result {
	ch := make(chan result, 1)

	go func() {
		reply := result{Status: "cancelled"}

		if stdin {
			var input result
			if json.NewDecoder(os.Stdin).Decode(&input) == nil {
				if card.Kind == botcomm.CardKindApproval && (input.Status == "approved" || input.Status == "rejected") ||
					card.Kind == botcomm.CardKindForm && input.Status == "submitted" && strings.TrimSpace(input.Answer) != "" {
					reply = input
				}
			}
		} else {
			reply = dialog(ctx, card)
		}

		ch <- reply
		close(ch)
	}()

	return ch
}

func dialog(ctx context.Context, card botcomm.AgentCard) result {
	approval := card.Kind == botcomm.CardKindApproval

	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		script := `on run argv
			set reply to display dialog (item 2 of argv) with title (item 1 of argv) default answer "" buttons {"Cancel", "Send"} default button "Send" cancel button "Cancel"
			return text returned of reply
		end run`

		if approval {
			script = `on run argv
				set reply to display dialog (item 2 of argv) with title (item 1 of argv) buttons {"Deny", "Approve"} default button "Deny"
				return button returned of reply
			end run`
		}

		cmd = exec.CommandContext(ctx, "/usr/bin/osascript", "-e", script, "--", card.Title, card.Summary)
	} else {
		args := []string{"--title=" + card.Title, "--text=" + card.Summary}
		if approval {
			args = append(args, "--question", "--no-markup", "--default-cancel", "--ok-label=Approve", "--cancel-label=Deny")
		} else {
			args = append(args, "--entry")
		}

		cmd = exec.CommandContext(ctx, "zenity", args...)
	}

	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "Local dialog cancelled or unavailable:", err)
		}

		return result{Status: "cancelled"}
	}

	text := strings.TrimSpace(string(out))
	if approval {
		if runtime.GOOS != "darwin" || text == "Approve" {
			return result{Status: "approved"}
		}

		return result{Status: "rejected"}
	}

	if text == "" {
		return result{Status: "cancelled"}
	}

	return result{Status: "submitted", Answer: text}
}
