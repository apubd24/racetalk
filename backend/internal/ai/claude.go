package ai

import (
	"context"
	"encoding/json"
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
	// Tools runs information tools (business_hours, faq_lookup, take_message) during the turn.
	// Without it only the call-control tools (transfer, take_message, end_call) are offered.
	Tools ToolRunner
}

// ToolRunner executes an agent tool for the current call and returns the result text for the model.
type ToolRunner interface {
	Run(ctx context.Context, a *Agent, name string, input map[string]any) (string, error)
}

// maxToolRounds bounds the tool loop: callers are waiting on a live line.
const maxToolRounds = 3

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
		case "business_hours":
			if c.Tools != nil {
				add(t, AllowedTools[t], map[string]any{}, nil)
			}
		case "faq_lookup":
			if c.Tools != nil {
				add(t, AllowedTools[t], map[string]any{"question": map[string]any{"type": "string", "description": "What the caller wants to know"}}, []string{"question"})
			}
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
	rep := &Reply{Action: Action{Kind: "none"}, Brain: "claude"}
	var text []string
	for round := 0; ; round++ {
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
		var results []anthropic.BetaContentBlockParamUnion
		terminal := false
		for _, block := range resp.Content {
			switch b := block.AsAny().(type) {
			case anthropic.BetaTextBlock:
				text = append(text, b.Text)
			case anthropic.BetaToolUseBlock:
				input, _ := b.Input.(map[string]any)
				if input == nil {
					input = map[string]any{}
					if raw, err := json.Marshal(b.Input); err == nil {
						json.Unmarshal(raw, &input)
					}
				}
				args := map[string]string{}
				for k, v := range input {
					args[k] = fmt.Sprint(v)
				}
				switch b.Name {
				case "transfer_to_queue":
					rep.Action, terminal = Action{Kind: "transfer", Args: args}, true
				case "end_call":
					rep.Action, terminal = Action{Kind: "end_call"}, true
				case "take_message":
					rep.Action = Action{Kind: "take_message", Args: args}
					if c.Tools == nil {
						terminal = true
						continue
					}
					fallthrough
				default:
					out, err := "tool not available", error(nil)
					if c.Tools != nil {
						out, err = c.Tools.Run(ctx, a, b.Name, input)
					}
					if err != nil {
						out = "error: " + err.Error()
					}
					results = append(results, anthropic.NewBetaToolResultBlock(b.ID, out, err != nil))
				}
			}
		}
		if terminal || len(results) == 0 || round >= maxToolRounds || resp.StopReason != anthropic.BetaStopReasonToolUse {
			break
		}
		// hand the tool results back, keeping the assistant turn exactly as returned
		params.Messages = append(params.Messages, resp.ToParam(), anthropic.NewBetaUserMessage(results...))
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
