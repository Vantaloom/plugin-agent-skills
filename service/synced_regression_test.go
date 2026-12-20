package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"

	acphostv1 "vantaloom.dev/proto/gen/vantaloom/plugins/acp_host/v1"
	skillsv1 "vantaloom.dev/proto/gen/vantaloom/plugins/agent_skills/v1"
)

type stubExternalSkillsClient struct {
	agents []*acphostv1.AgentContextSources
	err    error
}

func (c *stubExternalSkillsClient) ListAgentContextSources(context.Context, *connect.Request[acphostv1.ListAgentContextSourcesRequest]) (*connect.Response[acphostv1.ListAgentContextSourcesResponse], error) {
	if c.err != nil {
		return nil, c.err
	}
	return connect.NewResponse(&acphostv1.ListAgentContextSourcesResponse{Agents: c.agents}), nil
}

func writeTestSkillDir(t *testing.T, dir, desc string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	md := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(md, []byte("---\ndescription: "+desc+"\n---\nBody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return md
}

func TestSyncedSkillsStableDisambiguationExcludeSourceAndUnicode(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	ccLintMD := writeTestSkillDir(t, filepath.Join(root, "cc", "lint"), "Claude lint skill")
	agyLintMD := writeTestSkillDir(t, filepath.Join(root, "agy", "lint"), "Antigravity lint skill")
	cnSkillMD := writeTestSkillDir(t, filepath.Join(root, "cc", "代码审查"), "中文技能")

	ext := &stubExternalSkillsClient{
		agents: []*acphostv1.AgentContextSources{
			{
				RuntimeId:   "claude-code",
				SyncEnabled: true,
				Sources: []*acphostv1.AgentContextSource{
					{Kind: "skill", Name: "lint", Path: ccLintMD},
					{Kind: "skill", Name: "代码审查", Path: cnSkillMD},
				},
			},
			{
				RuntimeId:   "antigravity",
				SyncEnabled: true,
				Sources: []*acphostv1.AgentContextSource{
					{Kind: "skill", Name: "lint", Path: agyLintMD},
				},
			},
		},
	}

	store, err := NewStoreWithExternal(t.TempDir(), nil, ext)
	if err != nil {
		t.Fatal(err)
	}

	// Disable `lint--claude-code` via SetSkillEnabled
	if _, err := store.SetSkillEnabled(ctx, connect.NewRequest(&skillsv1.SetSkillEnabledRequest{
		Scope:   skillsv1.SkillScope_SKILL_SCOPE_SYSTEM,
		Name:    "lint--claude-code",
		Enabled: false,
	})); err != nil {
		t.Fatal(err)
	}

	// Exclude `antigravity` (P0-02 & P1-01): `lint--claude-code` MUST NOT rename to `lint` or re-enable itself!
	exclList, err := store.listSystemSkills(ctx, nativeExclusion{
		source: "antigravity",
		track:  acphostv1.AgentTrackMode_AGENT_TRACK_MODE_OFFICIAL_SUBSCRIPTION,
	})
	if err != nil {
		t.Fatal(err)
	}
	sawDisambiguated := false
	sawUnicode := false
	for _, sk := range exclList {
		if sk.GetName() == "lint" {
			t.Fatalf("CRITICAL P0-02 regression: lint--claude-code renamed to lint under excludeSource")
		}
		if sk.GetName() == "lint--claude-code" {
			sawDisambiguated = true
			if sk.GetEnabled() {
				t.Fatalf("CRITICAL P0-02 regression: disabled lint--claude-code re-enabled under excludeSource")
			}
		}
		if sk.GetOriginName() == "代码审查" && strings.HasPrefix(sk.GetName(), "ext-") {
			sawUnicode = true
		}
	}
	if !sawDisambiguated || !sawUnicode {
		t.Fatalf("missing expected skills (disambiguated=%v unicode=%v): %+v", sawDisambiguated, sawUnicode, exclList)
	}

	// TurnContext with ExcludeSource="antigravity" omits antigravity skills (P1-01).
	tcRes, err := (TurnContext{Store: store}).ProvideTurnContext(ctx, connect.NewRequest(&acphostv1.ProvideTurnContextRequest{
		ExcludeSource: "antigravity",
		TrackMode:     acphostv1.AgentTrackMode_AGENT_TRACK_MODE_CUSTOM_GATEWAY,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(tcRes.Msg.GetText(), "Antigravity lint skill") || strings.Contains(tcRes.Msg.GetText(), "Claude lint skill") {
		t.Fatalf("expected excluded antigravity skill and disabled claude skill omitted from turn context, got:\n%s", tcRes.Msg.GetText())
	}
	if !strings.Contains(tcRes.Msg.GetText(), "中文技能") {
		t.Fatalf("expected enabled Unicode skill included in turn context, got:\n%s", tcRes.Msg.GetText())
	}

	// R3: a failing acp-host is an error, not a silent drop of every synced skill …
	ext.err = errors.New("dial acp-host: connection refused")
	if _, err := store.listSystemSkills(ctx, nativeExclusion{}); err == nil {
		t.Fatal("a failing acp-host must fail the list, not drop the synced skills silently")
	}
	// … while acp-host switched off (no provider) just means there is nothing to sync from.
	ext.err = connect.NewError(connect.CodeUnavailable, errors.New("capability provider unavailable: acp-host"))
	if _, err := store.listSystemSkills(ctx, nativeExclusion{}); err != nil {
		t.Fatalf("acp-host switched off should list Vantaloom's own skills only, got %v", err)
	}
}

// R1: an agent that keeps its own skills is excluded only where it reads them natively in this track — Antigravity on
// an isolated --gemini-dir still reads ~/.agents/skills (every track) but not ~/.gemini/config/skills (official only).
func TestNativeExclusionFollowsTheSourcesTracks(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	sharedMD := writeTestSkillDir(t, filepath.Join(root, "agents", "shared"), "Shared skill")
	geminiMD := writeTestSkillDir(t, filepath.Join(root, "gemini", "only-gemini"), "Gemini skill")
	all := []acphostv1.AgentTrackMode{
		acphostv1.AgentTrackMode_AGENT_TRACK_MODE_OFFICIAL_SUBSCRIPTION,
		acphostv1.AgentTrackMode_AGENT_TRACK_MODE_CUSTOM_GATEWAY,
		acphostv1.AgentTrackMode_AGENT_TRACK_MODE_DIRECT_ENDPOINT,
	}
	official := []acphostv1.AgentTrackMode{acphostv1.AgentTrackMode_AGENT_TRACK_MODE_OFFICIAL_SUBSCRIPTION}
	ext := &stubExternalSkillsClient{agents: []*acphostv1.AgentContextSources{
		{RuntimeId: "codex", SyncEnabled: true, Sources: []*acphostv1.AgentContextSource{
			{Kind: "skill", Name: "shared", Path: sharedMD, Modes: all},
		}},
		{RuntimeId: "antigravity", SyncEnabled: true, Sources: []*acphostv1.AgentContextSource{
			{Kind: "skill", Name: "shared", Path: sharedMD, Modes: all},
			{Kind: "skill", Name: "only-gemini", Path: geminiMD, Modes: official},
		}},
	}}
	store, err := NewStoreWithExternal(t.TempDir(), nil, ext)
	if err != nil {
		t.Fatal(err)
	}
	names := func(track acphostv1.AgentTrackMode) []string {
		t.Helper()
		list, err := store.listSystemSkills(ctx, nativeExclusion{source: "antigravity", track: track})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, sk := range list {
			out = append(out, sk.GetName())
		}
		return out
	}
	if got := names(acphostv1.AgentTrackMode_AGENT_TRACK_MODE_CUSTOM_GATEWAY); strings.Join(got, ",") != "only-gemini" {
		t.Fatalf("gateway track: agy reads ~/.agents natively but not ~/.gemini — want only-gemini, got %v", got)
	}
	if got := names(acphostv1.AgentTrackMode_AGENT_TRACK_MODE_OFFICIAL_SUBSCRIPTION); len(got) != 0 {
		t.Fatalf("official track: agy reads both natively — want none, got %v", got)
	}
	// Without an exclusion (any other agent) both are listed once, the shared folder with both sources.
	list, err := store.listSystemSkills(ctx, nativeExclusion{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("want both skills once, got %+v", list)
	}
	for _, sk := range list {
		if sk.GetName() == "shared" && strings.Join(sk.GetSources(), ",") != "codex,antigravity" {
			t.Fatalf("shared folder sources = %v", sk.GetSources())
		}
	}
}
