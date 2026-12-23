package cluster

import (
	"context"
	"errors"
	"log/slog"

	"github.com/apubd24/racetalk/backend/internal/callcontrol"
	"github.com/apubd24/racetalk/backend/internal/connect"
	"github.com/apubd24/racetalk/backend/internal/voiceblast"
)

// Originator places platform-originated calls (VoiceBlast, voice OTP, click-to-call) on the
// node the distribution policy picks, trying the next node when ARI on one fails.
// When no media node is registered yet it uses the single ARI from the environment (Fallback).
type Originator struct {
	S             *Service
	Trunk         string
	Fallback      voiceblast.Originator
	FallbackClick connect.ClickDialer
}

func (o *Originator) ari(n Node) *callcontrol.ARI {
	base, user, pass := o.S.ARIFor(n)
	return &callcontrol.ARI{BaseURL: base, User: user, Pass: pass, Trunk: o.Trunk, DB: o.S.D.DB}
}

func (o *Originator) candidates(ctx context.Context, pool, tenant string) ([]Node, error) {
	nodes, _, err := o.S.Route(ctx, pool, tenant)
	if err != nil {
		return nil, err
	}
	var out []Node
	for _, n := range nodes {
		if n.ARIURL != "" {
			out = append(out, n)
		}
	}
	return out, nil
}

func (o *Originator) hasNodes(ctx context.Context) bool {
	nodes, _, err := o.S.snapshot(ctx)
	return err == nil && len(nodes) > 0
}

func (o *Originator) Originate(ctx context.Context, req voiceblast.CallRequest) (string, error) {
	if !o.hasNodes(ctx) && o.Fallback != nil {
		return o.Fallback.Originate(ctx, req)
	}
	nodes, err := o.candidates(ctx, "voiceblast", req.TenantID)
	if err != nil {
		return "", err
	}
	var last error = ErrNoNode
	for _, n := range nodes {
		id, err := o.ari(n).Originate(ctx, req)
		if err == nil {
			return id, nil
		}
		slog.Warn("originate failed, trying next node", "node", n.Name, "err", err)
		last = err
	}
	return "", last
}

func (o *Originator) ClickToCall(ctx context.Context, tenantID, extUser, to, callerID string, maxSeconds int64) (string, error) {
	if !o.hasNodes(ctx) && o.FallbackClick != nil {
		return o.FallbackClick.ClickToCall(ctx, tenantID, extUser, to, callerID, maxSeconds)
	}
	nodes, err := o.candidates(ctx, "pbx", tenantID)
	if err != nil {
		return "", err
	}
	last := errors.New("no media node with ARI configured")
	for _, n := range nodes {
		id, err := o.ari(n).ClickToCall(ctx, tenantID, extUser, to, callerID, maxSeconds)
		if err == nil {
			return id, nil
		}
		last = err
	}
	return "", last
}
