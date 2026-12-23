// Package ai owns AI voice agents: configuration, knowledge base, the conversation "brain"
// (Claude via the Anthropic SDK, with an offline rules brain fallback) and the simulator.
// Speech (STT/TTS) runs in the AI gateway; this package works on text turns.
package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/billing"
	"github.com/apubd24/racetalk/backend/internal/db"
	"github.com/apubd24/racetalk/backend/internal/httpx"
	"github.com/apubd24/racetalk/backend/internal/pbx"
)

type Agent struct {
	ID           string         `json:"id"`
	TenantID     string         `json:"-"`
	Name         string         `json:"name"`
	Template     string         `json:"template"`
	Persona      map[string]any `json:"persona"`
	Languages    []string       `json:"languages"`
	Voice        string         `json:"voice"`
	SystemPrompt string         `json:"system_prompt"`
	Tools        []string       `json:"tools"`
	HandoffQueue *string        `json:"handoff_queue_id"`
	MaxSeconds   int            `json:"max_call_seconds"`
	Enabled      bool           `json:"enabled"`
	Status       string         `json:"status"`
	Version      int            `json:"version"`
}

type NewAgent struct {
	Name         string         `json:"name"`
	Template     string         `json:"template"`
	Persona      map[string]any `json:"persona"`
	Languages    []string       `json:"languages"`
	SystemPrompt string         `json:"system_prompt"`
	Tools        []string       `json:"tools"`
	HandoffQueue *string        `json:"handoff_queue_id"`
	Enabled      bool           `json:"enabled"`
	// StarterDraft is set only by provisioning: the starter kit always gets a draft
	// receptionist (as a preview), even on packages whose AI agent limit is 0.
	StarterDraft bool `json:"-"`
}

// AllowedTools are the only tools an AI agent may be given. Each is tenant-checked by the controller.
var AllowedTools = map[string]string{
	"transfer_to_queue": "Transfer the caller to the human team when they ask for a person or you cannot help.",
	"take_message":      "Take a message (caller name, phone and message) for the team to call back.",
	"business_hours":    "Tell the caller the office hours.",
	"faq_lookup":        "Answer from the company knowledge base.",
	"end_call":          "End the call politely when the caller is done.",
}

func CreateAgent(ctx context.Context, tx pgx.Tx, tenantID string, a NewAgent) (string, error) {
	if a.StarterDraft {
		a.Enabled = false
	} else if err := pbx.CheckLimit(ctx, tx, tenantID, "ai_agents"); err != nil {
		return "", err
	}
	for _, t := range a.Tools {
		if _, ok := AllowedTools[t]; !ok {
			return "", httpx.BadRequest("unknown tool " + t)
		}
	}
	if len(a.Languages) == 0 {
		a.Languages = []string{"bn", "en"}
	}
	if a.Template == "" {
		a.Template = "custom"
	}
	persona, _ := json.Marshal(a.Persona)
	status := "draft"
	if a.Enabled {
		status = "published"
	}
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO ai_agents(tenant_id,name,template,persona,languages,system_prompt,tools,handoff_queue_id,enabled,status)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id`,
		tenantID, a.Name, a.Template, persona, a.Languages, a.SystemPrompt, a.Tools, a.HandoffQueue, a.Enabled, status).Scan(&id)
	if db.IsUniqueViolation(err) {
		return "", httpx.Conflict("AI agent " + a.Name + " already exists")
	}
	return id, err
}

// AddKnowledge stores a document and its retrieval chunks (RAG).
func AddKnowledge(ctx context.Context, q db.Querier, tenantID string, agentID *string, title, source, content string) (string, error) {
	var id string
	err := q.QueryRow(ctx, `INSERT INTO ai_kb_documents(tenant_id,ai_agent_id,title,source,content) VALUES ($1,$2,$3,$4,$5) RETURNING id`,
		tenantID, agentID, title, source, content).Scan(&id)
	if err != nil {
		return "", err
	}
	for i, c := range Chunk(content, 600) {
		if _, err := q.Exec(ctx, `INSERT INTO ai_kb_chunks(document_id,tenant_id,ai_agent_id,idx,title,body) VALUES ($1,$2,$3,$4,$5,$6)`,
			id, tenantID, agentID, i, title, c); err != nil {
			return "", err
		}
	}
	return id, nil
}

// Chunk splits text into pieces of at most max runes on paragraph, then sentence, boundaries.
// Each chunk is retrieved on its own, so answers stay short and relevant on a phone call.
func Chunk(text string, max int) []string {
	var out []string
	var cur []rune
	flush := func() {
		if t := strings.TrimSpace(string(cur)); t != "" {
			out = append(out, t)
		}
		cur = cur[:0]
	}
	sentRe := regexp.MustCompile(`[^.!?।\n]+[.!?।]*\s*`)
	for _, para := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n") {
		for _, sent := range sentRe.FindAllString(para, -1) {
			r := []rune(sent)
			for len(r) > max { // a single very long sentence
				flush()
				out = append(out, strings.TrimSpace(string(r[:max])))
				r = r[max:]
			}
			if len(cur)+len(r) > max {
				flush()
			}
			cur = append(cur, r...)
		}
		if len(cur) > max/2 {
			flush()
		} else if len(cur) > 0 {
			cur = append(cur, '\n')
		}
	}
	flush()
	return out
}

func load(ctx context.Context, q db.Querier, tenantID, id string) (*Agent, error) {
	var a Agent
	var persona []byte
	err := q.QueryRow(ctx, `SELECT id,tenant_id,name,template,persona,languages,voice,system_prompt,tools,handoff_queue_id,max_call_seconds,enabled,status,version
		FROM ai_agents WHERE id=$1 AND tenant_id=$2`, id, tenantID).Scan(&a.ID, &a.TenantID, &a.Name, &a.Template, &persona, &a.Languages, &a.Voice,
		&a.SystemPrompt, &a.Tools, &a.HandoffQueue, &a.MaxSeconds, &a.Enabled, &a.Status, &a.Version)
	if err != nil {
		return nil, httpx.ErrNotFound
	}
	json.Unmarshal(persona, &a.Persona)
	return &a, nil
}

// ---------------------------------------------------------------- knowledge retrieval

var wordRe = regexp.MustCompile(`[\p{L}\p{M}\p{N}]+`)

func words(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range wordRe.FindAllString(strings.ToLower(s), -1) {
		if len([]rune(w)) > 2 {
			m[w] = true
		}
	}
	return m
}

// Retrieve returns the k knowledge chunks that best match the caller's words: PostgreSQL full-text
// ranking (ts_rank_cd over the 'simple' configuration, which works for Bangla and English) on the
// chunk index, falling back to word overlap over whole documents.
func Retrieve(ctx context.Context, q db.Querier, tenantID, agentID, query string, k int) ([]string, error) {
	var terms []string
	for w := range words(query) {
		terms = append(terms, w)
	}
	sort.Strings(terms)
	if len(terms) > 0 {
		rows, err := q.Query(ctx, `SELECT title, body FROM ai_kb_chunks, to_tsquery('simple', $3) query
			WHERE tenant_id=$1 AND (ai_agent_id IS NULL OR ai_agent_id=$2) AND tsv @@ query
			ORDER BY ts_rank_cd(tsv, query) DESC, idx LIMIT $4`, tenantID, agentID, strings.Join(terms, " | "), k)
		if err != nil {
			return nil, err
		}
		var out []string
		for rows.Next() {
			var t, b string
			if err := rows.Scan(&t, &b); err != nil {
				rows.Close()
				return nil, err
			}
			out = append(out, t+": "+b)
		}
		rows.Close()
		if len(out) > 0 {
			return out, nil
		}
	}
	return retrieveOverlap(ctx, q, tenantID, agentID, query, k)
}

func retrieveOverlap(ctx context.Context, q db.Querier, tenantID, agentID, query string, k int) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT title, content FROM ai_kb_documents WHERE tenant_id=$1 AND (ai_agent_id IS NULL OR ai_agent_id=$2)`, tenantID, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	qw := words(query)
	type scored struct {
		text  string
		score int
	}
	var all []scored
	for rows.Next() {
		var t, c string
		if err := rows.Scan(&t, &c); err != nil {
			return nil, err
		}
		s := 0
		for w := range words(t + " " + c) {
			if qw[w] {
				s++
			}
		}
		all = append(all, scored{t + ": " + c, s})
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].score > all[j].score })
	var out []string
	for i := 0; i < len(all) && i < k; i++ {
		if all[i].score > 0 || len(all) <= k {
			out = append(out, all[i].text)
		}
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------- brain

type Turn struct {
	Role string `json:"role"` // caller | agent
	Text string `json:"text"`
}

type Action struct {
	Kind string            `json:"kind"` // none | transfer | take_message | end_call
	Args map[string]string `json:"args,omitempty"`
}

type Reply struct {
	Text   string `json:"text"`
	Action Action `json:"action"`
	Brain  string `json:"brain"`
}

type Brain interface {
	Reply(ctx context.Context, a *Agent, knowledge []string, history []Turn, caller string) (*Reply, error)
}

func company(a *Agent) string {
	if c, ok := a.Persona["company"].(string); ok && c != "" {
		return c
	}
	return "our company"
}

func greeting(a *Agent, lang string) string {
	if g, ok := a.Persona["greeting_"+lang].(string); ok && g != "" {
		return g
	}
	if lang == "bn" {
		return "আসসালামু আলাইকুম, " + company(a) + "-এ কল করার জন্য ধন্যবাদ। আমি একজন এআই সহকারী। কীভাবে সাহায্য করতে পারি?"
	}
	return "Hello, thank you for calling " + company(a) + ". I'm an AI assistant. How can I help you?"
}

func isBangla(s string) bool {
	for _, r := range s {
		if r >= 0x0980 && r <= 0x09FF {
			return true
		}
	}
	return false
}

// RulesBrain answers without any external AI vendor: greeting, KB match, hand-off keywords.
type RulesBrain struct{}

var handoffWords = []string{"human", "agent", "person", "operator", "representative", "talk to sales", "talk to someone", "speak to", "sales team", "মানুষ", "এজেন্ট", "অপারেটর", "কথা বলতে চাই"}
var byeWords = []string{"bye", "thanks", "thank you", "ধন্যবাদ", "আল্লাহ হাফেজ"}

func (RulesBrain) Reply(_ context.Context, a *Agent, kb []string, history []Turn, caller string) (*Reply, error) {
	lang := "en"
	if isBangla(caller) {
		lang = "bn"
	}
	low := strings.ToLower(caller)
	if strings.TrimSpace(caller) == "" && len(history) == 0 {
		return &Reply{Text: greeting(a, lang), Action: Action{Kind: "none"}, Brain: "rules"}, nil
	}
	for _, w := range handoffWords {
		if strings.Contains(low, w) {
			t := "Sure, I'm connecting you to our team now."
			if lang == "bn" {
				t = "অবশ্যই, আমি আপনাকে আমাদের টিমের সাথে যুক্ত করছি।"
			}
			return &Reply{Text: t, Action: Action{Kind: "transfer"}, Brain: "rules"}, nil
		}
	}
	for _, w := range byeWords {
		if strings.Contains(low, w) {
			t := "Thank you for calling " + company(a) + ". Goodbye!"
			if lang == "bn" {
				t = "কল করার জন্য ধন্যবাদ। আল্লাহ হাফেজ!"
			}
			return &Reply{Text: t, Action: Action{Kind: "end_call"}, Brain: "rules"}, nil
		}
	}
	if len(kb) > 0 {
		ans := kb[0]
		if _, after, ok := strings.Cut(ans, ": "); ok {
			ans = after
		}
		if len([]rune(ans)) > 300 {
			ans = string([]rune(ans)[:300])
		}
		return &Reply{Text: ans, Action: Action{Kind: "none"}, Brain: "rules"}, nil
	}
	t := "I'm not sure about that. Would you like me to connect you to our team?"
	if lang == "bn" {
		t = "এ বিষয়ে আমি নিশ্চিত নই। আপনি কি আমাদের টিমের সাথে কথা বলতে চান?"
	}
	return &Reply{Text: t, Action: Action{Kind: "none"}, Brain: "rules"}, nil
}

// SystemPrompt builds the instructions for an LLM brain.
func SystemPrompt(a *Agent, kb []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are %q, a phone assistant for %s. You are speaking on a live phone call, so your words will be read aloud by text-to-speech.\n", a.Name, company(a))
	b.WriteString("Reply in one to three short sentences, in the same language the caller uses (Bangla or English). No lists, markdown, emojis or URLs.\n")
	b.WriteString("Tell the caller you are an AI assistant if they ask. Never invent prices, policies or account details: answer only from the company information below, and offer to connect a person when you do not know.\n")
	b.WriteString("Never ask for passwords, PINs, OTP codes or full card numbers.\n")
	if a.SystemPrompt != "" {
		b.WriteString("\nCompany instructions:\n" + a.SystemPrompt + "\n")
	}
	if len(kb) > 0 {
		b.WriteString("\nCompany information:\n")
		for _, k := range kb {
			b.WriteString("- " + k + "\n")
		}
	}
	return b.String()
}

// ---------------------------------------------------------------- HTTP

type Handler struct {
	D     *app.Deps
	Brain Brain
}

func (h *Handler) Routes(mux *http.ServeMux, wrap func(http.HandlerFunc) http.Handler) {
	mux.Handle("GET /api/v1/ai/agents", wrap(httpx.H(h.list)))
	mux.Handle("POST /api/v1/ai/agents", wrap(httpx.H(h.create)))
	mux.Handle("PATCH /api/v1/ai/agents/{id}", wrap(httpx.H(h.update)))
	mux.Handle("POST /api/v1/ai/agents/{id}/publish", wrap(httpx.H(h.publish)))
	mux.Handle("GET /api/v1/ai/agents/{id}/knowledge", wrap(httpx.H(h.listKB)))
	mux.Handle("POST /api/v1/ai/agents/{id}/knowledge", wrap(httpx.H(h.addKB)))
	mux.Handle("POST /api/v1/ai/agents/{id}/simulate", wrap(httpx.H(h.simulate)))
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	rows, err := h.D.DB.Query(r.Context(), `SELECT id FROM ai_agents WHERE tenant_id=$1 ORDER BY name`, t)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	out := []*Agent{}
	for _, id := range ids {
		a, err := load(r.Context(), h.D.DB, t, id)
		if err == nil {
			out = append(out, a)
		}
	}
	httpx.JSON(w, 200, map[string]any{"agents": out, "tools": AllowedTools})
	return nil
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	if err := httpx.RequireRole(r, "tenant_admin"); err != nil {
		return err
	}
	var in NewAgent
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	in.Enabled = false // publish separately (entitlement check)
	var id string
	err = db.InTx(r.Context(), h.D.DB, func(tx pgx.Tx) error {
		var err error
		id, err = CreateAgent(r.Context(), tx, t, in)
		return err
	})
	if err != nil {
		return err
	}
	httpx.JSON(w, 201, map[string]any{"id": id})
	return nil
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	if err := httpx.RequireRole(r, "tenant_admin"); err != nil {
		return err
	}
	var in struct {
		SystemPrompt *string        `json:"system_prompt"`
		Persona      map[string]any `json:"persona"`
		Tools        []string       `json:"tools"`
		HandoffQueue *string        `json:"handoff_queue_id"`
		Languages    []string       `json:"languages"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	for _, x := range in.Tools {
		if _, ok := AllowedTools[x]; !ok {
			return httpx.BadRequest("unknown tool " + x)
		}
	}
	var persona []byte
	if in.Persona != nil {
		persona, _ = json.Marshal(in.Persona)
	}
	tag, err := h.D.DB.Exec(r.Context(), `UPDATE ai_agents SET system_prompt=COALESCE($3,system_prompt), persona=COALESCE($4,persona),
		tools=COALESCE($5,tools), handoff_queue_id=COALESCE($6,handoff_queue_id), languages=COALESCE($7,languages), version=version+1
		WHERE id=$1 AND tenant_id=$2`, r.PathValue("id"), t, in.SystemPrompt, persona, in.Tools, in.HandoffQueue, in.Languages)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.ErrNotFound
	}
	httpx.JSON(w, 200, map[string]any{"ok": true})
	return nil
}

func (h *Handler) publish(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	if err := httpx.RequireRole(r, "tenant_admin"); err != nil {
		return err
	}
	plan, err := billing.PlanOf(r.Context(), h.D.DB, t)
	if err != nil || !plan.Bool("ai") {
		return httpx.PaymentRequired("ai_not_in_plan", "AI agents are not in your package; upgrade or buy AI minutes")
	}
	tag, err := h.D.DB.Exec(r.Context(), `UPDATE ai_agents SET enabled=true, status='published' WHERE id=$1 AND tenant_id=$2`, r.PathValue("id"), t)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.ErrNotFound
	}
	httpx.JSON(w, 200, map[string]any{"status": "published"})
	return nil
}

func (h *Handler) listKB(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	rows, err := h.D.DB.Query(r.Context(), `SELECT id,title,source,length(content) FROM ai_kb_documents WHERE tenant_id=$1 AND (ai_agent_id=$2 OR ai_agent_id IS NULL) ORDER BY created_at`, t, r.PathValue("id"))
	if err != nil {
		return err
	}
	type D struct {
		ID     string `json:"id"`
		Title  string `json:"title"`
		Source string `json:"source"`
		Chars  int    `json:"chars"`
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (D, error) {
		var d D
		err := r.Scan(&d.ID, &d.Title, &d.Source, &d.Chars)
		return d, err
	})
	if out == nil {
		out = []D{}
	}
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"documents": out})
	return nil
}

func (h *Handler) addKB(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	var in struct {
		Title   string `json:"title"`
		Content string `json:"content"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	if len(in.Content) == 0 || len(in.Content) > 200_000 {
		return httpx.BadRequest("content must be 1 to 200,000 characters")
	}
	if _, err := load(r.Context(), h.D.DB, t, r.PathValue("id")); err != nil {
		return err
	}
	agentID := r.PathValue("id")
	id, err := AddKnowledge(r.Context(), h.D.DB, t, &agentID, in.Title, "faq", in.Content)
	if err != nil {
		return err
	}
	httpx.JSON(w, 201, map[string]any{"id": id})
	return nil
}

// simulate runs one text turn of the agent (portal simulator, and the AI gateway's converse call).
func (h *Handler) simulate(w http.ResponseWriter, r *http.Request) error {
	t, err := httpx.TenantOf(r)
	if err != nil {
		return err
	}
	var in struct {
		History []Turn `json:"history"`
		Message string `json:"message"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	a, err := load(r.Context(), h.D.DB, t, r.PathValue("id"))
	if err != nil {
		return err
	}
	rep, err := Converse(r.Context(), h.D.DB, h.Brain, a, in.History, in.Message)
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, rep)
	return nil
}

// Converse retrieves knowledge and asks the brain; on any brain error it falls back to the rules brain.
func Converse(ctx context.Context, q db.Querier, brain Brain, a *Agent, history []Turn, msg string) (*Reply, error) {
	kb, err := Retrieve(ctx, q, a.TenantID, a.ID, msg, 4)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(msg) == "" && len(history) == 0 {
		lang := "bn"
		if len(a.Languages) > 0 {
			lang = a.Languages[0]
		}
		return &Reply{Text: greeting(a, lang), Action: Action{Kind: "none"}, Brain: "greeting"}, nil
	}
	if brain != nil {
		if rep, err := brain.Reply(ctx, a, kb, history, msg); err == nil {
			return rep, nil
		}
	}
	return RulesBrain{}.Reply(ctx, a, kb, history, msg)
}

// Load returns a tenant's AI agent (used by the AI gateway converse endpoint).
func Load(ctx context.Context, q db.Querier, tenantID, id string) (*Agent, error) {
	return load(ctx, q, tenantID, id)
}
