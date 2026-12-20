package ai

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// ClaudeBrain runs agent turns on Claude through the official Anthropic Go SDK.
// Enabled when AI_LLM_PROVIDER=anthropic; credentials come from ANTHROPIC_API_KEY (or the SDK's other credential sources).
// Effort is low by default because callers are waiting on a live phone line.
type ClaudeBrain struct {
	Client anthropic.Client
	Model  string
	Effort anthropic.BetaOutputConfigEffort
}

func NewClaudeBrainFromEnv() *ClaudeBrain {
	model := os.Getenv("AI_LLM_MODEL")
	if model == "" {
		model = "claude-opus-5-5"
	}
	effort := anthropic.BetaOutputConfigEffort(os.Getenv("AI_LLM_EFFORT"))
	if effort == "" {
		effort = anthropic.BetaOutputConfigEffortLow
	}
	return &ClaudeBrain{Client: anthropic.NewClient(option.WithMaxRetries(1)), Model: model, Effort: effort}
}

func (c *ClaudeBrain) tools(a *Agent) []anthropic.BetaToolUnionParam {
	var out []anthropic.BetaToolUnionParam
	add := func(name, desc string, props map[string]any, req []string) {
		if req == nil {
			req = []string{}
		}
		out = append(out, anthropic.BetaToolUnionParam{OfTool: &anthropic.BetaToolParam{
			Name:        name,
			Description: anthropic.String(desc),
			Strict:      anthropic.Bool(true),
			InputSchema: anthropic.BetaToolInputSchemaParam{
				Properties:  props,
				Required:    req,
				ExtraFields: map[string]any{"additionalProperties": false},
			},
		}})
	}
	for _, t := range a.Tools {
		switch t {
		case "transfer_to_queue":
			add(t, AllowedTools[t], map[string]any{"reason": map[string]any{"type": "string", "description": "Short reason for the transfer"}}, []string{"reason"})
		case "take_message":
			add(t, AllowedTools[t], map[string]any{
				"name":    map[string]any{"type": "string"},
				"phone":   map[string]any{"type": "string"},
				"message": map[string]any{"type": "string"},
			}, []string{"name", "phone", "message"})
		case "end_call":
			add(t, AllowedTools[t], map[string]any{}, nil)
		}
	}
	return out
}

func (c *ClaudeBrain) Reply(ctx context.Context, a *Agent, kb []string, history []Turn, caller string) (*Reply, error) {
	var msgs []anthropic.BetaMessageParam
	for _, t := range history {
		if strings.TrimSpace(t.Text) == "" {
			continue
		}
		if t.Role == "agent" {
			msgs = append(msgs, anthropic.BetaMessageParam{OfAssistant: &anthropic.BetaAssistantMessageParam{
				Content: []anthropic.BetaContentBlockParamUnion{anthropic.NewBetaTextBlock(t.Text)}}})
		} else {
			msgs = append(msgs, anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(t.Text)))
		}
	}
	msgs = append(msgs, anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(caller)))

	params := anthropic.BetaMessageNewParams{
		Model:        c.Model,
		MaxTokens:    1024,
		System:       []anthropic.BetaTextBlockParam{{Text: SystemPrompt(a, kb)}},
		Messages:     msgs,
		OutputConfig: anthropic.BetaOutputConfigParam{Effort: c.Effort},
		Fallbacks:    anthropic.BetaFallbacksParamOfDefault(),
		Betas:        []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01},
	}
	if tools := c.tools(a); len(tools) > 0 {
		params.Tools = tools
	}
	resp, err := c.Client.Beta.Messages.New(ctx, params)
	if err != nil {
		var apierr *anthropic.Error
		if errors.As(err, &apierr) {
			return nil, fmt.Errorf("anthropic API status %d", apierr.StatusCode)
		}
		return nil, err
	}
	if resp.StopReason == anthropic.BetaStopReasonRefusal {
		return &Reply{Text: "Let me connect you to our team.", Action: Action{Kind: "transfer", Args: map[string]string{"reason": "refusal"}}, Brain: "claude"}, nil
	}
	rep := &Reply{Action: Action{Kind: "none"}, Brain: "claude"}
	var text []string
	for _, block := range resp.Content {
		switch b := block.AsAny().(type) {
		case anthropic.BetaTextBlock:
			text = append(text, b.Text)
		case anthropic.BetaToolUseBlock:
			args := map[string]string{}
			if m, ok := b.Input.(map[string]any); ok {
				for k, v := range m {
					args[k] = fmt.Sprint(v)
				}
			}
			switch b.Name {
			case "transfer_to_queue":
				rep.Action = Action{Kind: "transfer", Args: args}
			case "take_message":
				rep.Action = Action{Kind: "take_message", Args: args}
			case "end_call":
				rep.Action = Action{Kind: "end_call"}
			}
		}
	}
	rep.Text = strings.TrimSpace(strings.Join(text, " "))
	if rep.Text == "" {
		switch rep.Action.Kind {
		case "transfer":
			rep.Text = "Please hold, I'm connecting you to our team."
		case "take_message":
			rep.Text = "Thank you, I've noted your message and our team will call you back."
		case "end_call":
			rep.Text = "Thank you for calling. Goodbye!"
		}
	}
	return rep, nil
}
