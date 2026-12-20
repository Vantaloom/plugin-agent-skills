package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"

	acphostv1 "vantaloom.dev/proto/gen/vantaloom/plugins/acp_host/v1"
	skillsv1 "vantaloom.dev/proto/gen/vantaloom/plugins/agent_skills/v1"
)

type fakeExternalSources struct {
	agents []*acphostv1.AgentContextSources
}

func (f *fakeExternalSources) ListAgentContextSources(_ context.Context, _ *connect.Request[acphostv1.ListAgentContextSourcesRequest]) (*connect.Response[acphostv1.ListAgentContextSourcesResponse], error) {
	return connect.NewResponse(&acphostv1.ListAgentContextSourcesResponse{Agents: f.agents}), nil
}

func writeTestSkill(t *testing.T, root, folder, name, desc, body string) string {
	t.Helper()
	p := filepath.Join(root, folder, "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	raw := "---\nname: " + name + "\ndescription: " + desc + "\n---\n" + body + "\n"
	if err := os.WriteFile(p, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSyncedSkillsDeduplicateSharedPathsAndDisambiguateNameCollisions(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	extRoot := t.TempDir()

	sharedSkill := writeTestSkill(t, filepath.Join(extRoot, "agents"), "find-skills", "find-skills", "shared agents skill", "BODY_SHARED")
	ccReview := writeTestSkill(t, filepath.Join(extRoot, "claude"), "review", "review", "claude review", "BODY_CC")
	cxReview := writeTestSkill(t, filepath.Join(extRoot, "codex"), "review", "review", "codex review", "BODY_CX")
	cxUnique := writeTestSkill(t, filepath.Join(extRoot, "codex"), "deploy-bot", "deploy-bot", "codex unique", "BODY_DEPLOY")
	agyOnly := writeTestSkill(t, filepath.Join(extRoot, "gemini"), "agy-helper", "agy-helper", "agy skill", "BODY_AGY")

	fake := &fakeExternalSources{
		agents: []*acphostv1.AgentContextSources{
			{
				RuntimeId: "claude-code", SyncEnabled: true,
				Sources: []*acphostv1.AgentContextSource{
					{Kind: "skill", Name: "review", Path: ccReview, Scope: "user"},
				},
			},
			{
				RuntimeId: "codex", SyncEnabled: true,
				Sources: []*acphostv1.AgentContextSource{
					{Kind: "skill", Name: "find-skills", Path: sharedSkill, Scope: "user"},
					{Kind: "skill", Name: "review", Path: cxReview, Scope: "user"},
					{Kind: "skill", Name: "deploy-bot", Path: cxUnique, Scope: "user"},
					{Kind: "skill", Name: "builtin-sys", Path: cxUnique, Scope: "system"}, // system scope ignored
				},
			},
			{
				RuntimeId: "antigravity", SyncEnabled: true,
				Sources: []*acphostv1.AgentContextSource{
					{Kind: "skill", Name: "find-skills", Path: sharedSkill, Scope: "global"},
					{Kind: "skill", Name: "agy-helper", Path: agyOnly, Scope: "global"},
				},
			},
		},
	}

	store, err := NewStoreWithExternal(dataDir, nil, fake)
	if err != nil {
		t.Fatal(err)
	}
	// Vantaloom also has its own "review" skill -> keeps bare "review"!
	if _, err := store.CreateSkill(ctx, connect.NewRequest(&skillsv1.CreateSkillRequest{
		Scope:       skillsv1.SkillScope_SKILL_SCOPE_SYSTEM,
		Name:        "review",
		Description: "vantaloom own review",
		Body:        "BODY_VTL",
	})); err != nil {
		t.Fatal(err)
	}

	res, err := store.ListSkills(ctx, connect.NewRequest(&skillsv1.ListSkillsRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]*skillsv1.Skill{}
	for _, sk := range res.Msg.GetSystem() {
		if _, dup := byName[sk.GetName()]; dup {
			t.Fatalf("duplicate skill name %q", sk.GetName())
		}
		byName[sk.GetName()] = sk
	}

	// Expected 6 skills: review (vantaloom), review--claude-code, review--codex, find-skills (shared once!), deploy-bot, agy-helper
	if len(byName) != 6 {
		t.Fatalf("got %d system skills: %v", len(byName), byName)
	}
	if byName["review"].GetSource() != "vantaloom" || byName["review"].GetReadOnly() {
		t.Fatalf("vantaloom review must win bare name: %+v", byName["review"])
	}
	if byName["review--claude-code"] == nil || !byName["review--claude-code"].GetReadOnly() || byName["review--claude-code"].GetOriginName() != "review" {
		t.Fatalf("expected review--claude-code: %+v", byName["review--claude-code"])
	}
	if byName["review--codex"] == nil || byName["review--codex"].GetSource() != "codex" {
		t.Fatalf("expected review--codex: %+v", byName["review--codex"])
	}
	shared := byName["find-skills"]
	if shared == nil || len(shared.GetSources()) != 2 {
		t.Fatalf("shared skill must appear once with both sources: %+v", shared)
	}

	// ExcludeSource="antigravity" omits agy-helper and shared ~/.agents/skills that antigravity already sees natively.
	resExcl, err := store.ListSkills(ctx, connect.NewRequest(&skillsv1.ListSkillsRequest{ExcludeSource: "antigravity"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, sk := range resExcl.Msg.GetSystem() {
		if sk.GetName() == "agy-helper" || sk.GetName() == "find-skills" {
			t.Fatalf("ExcludeSource=antigravity must omit %s", sk.GetName())
		}
	}

	// Deleting a read-only external skill is refused with FailedPrecondition; toggling enabled works!
	if _, err := store.DeleteSkill(ctx, connect.NewRequest(&skillsv1.DeleteSkillRequest{
		Scope: skillsv1.SkillScope_SKILL_SCOPE_SYSTEM, Name: "deploy-bot",
	})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("expected FailedPrecondition deleting external skill, got %v", err)
	}
	if _, err := store.SetSkillEnabled(ctx, connect.NewRequest(&skillsv1.SetSkillEnabledRequest{
		Scope: skillsv1.SkillScope_SKILL_SCOPE_SYSTEM, Name: "deploy-bot", Enabled: false,
	})); err != nil {
		t.Fatal(err)
	}

	// TurnContext includes enabled synced skills and resolves `/skill:review--claude-code`!
	tcRes, err := (TurnContext{Store: store}).ProvideTurnContext(ctx, connect.NewRequest(&acphostv1.ProvideTurnContextRequest{
		PromptText: "run /skill:review--claude-code now",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(tcRes.Msg.GetText(), "deploy-bot") {
		t.Fatalf("disabled synced skill must not enter turn context: %s", tcRes.Msg.GetText())
	}
	if !strings.Contains(tcRes.Msg.GetTurnText(), "BODY_CC") {
		t.Fatalf("named synced skill body missing: %s", tcRes.Msg.GetTurnText())
	}

	// Turning off sync on claude-code removes review--claude-code immediately on next scan.
	fake.agents[0].SyncEnabled = false
	resAfterOff, err := store.ListSkills(ctx, connect.NewRequest(&skillsv1.ListSkillsRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	for _, sk := range resAfterOff.Msg.GetSystem() {
		if sk.GetName() == "review--claude-code" {
			t.Fatalf("unsynced claude skill must disappear")
		}
	}
}
