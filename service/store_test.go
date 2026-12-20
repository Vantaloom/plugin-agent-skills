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

type fakeSessions struct{ root string }

func (f fakeSessions) CapabilitiesDir(_ context.Context, convID string) (string, error) {
	dir := filepath.Join(f.root, convID, "capabilities")
	return dir, os.MkdirAll(dir, 0o755)
}

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := NewStore(t.TempDir(), fakeSessions{root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

const (
	sys  = skillsv1.SkillScope_SKILL_SCOPE_SYSTEM
	sess = skillsv1.SkillScope_SKILL_SCOPE_SESSION
)

func create(t *testing.T, s *Store, scope skillsv1.SkillScope, conv, name, desc string) {
	t.Helper()
	if _, err := s.CreateSkill(context.Background(), connect.NewRequest(&skillsv1.CreateSkillRequest{
		Scope: scope, ConversationId: conv, Name: name, Description: desc, Body: "Do the thing.",
	})); err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
}

func turnContext(t *testing.T, s *Store, conv string) (string, string) {
	t.Helper()
	res, err := TurnContext{Store: s}.ProvideTurnContext(context.Background(), connect.NewRequest(&acphostv1.ProvideTurnContextRequest{ConversationId: conv}))
	if err != nil {
		t.Fatal(err)
	}
	return res.Msg.GetFingerprint(), res.Msg.GetText()
}

func TestSessionSkillShadowsSystemSkillOfSameName(t *testing.T) {
	s := newTestStore(t)
	create(t, s, sys, "", "review", "system review")
	create(t, s, sys, "", "deploy", "system deploy")
	create(t, s, sess, "c1", "review", "session review")

	_, text := turnContext(t, s, "c1")
	if !strings.Contains(text, "session review") || strings.Contains(text, "system review") || !strings.Contains(text, "system deploy") {
		t.Fatalf("session skill should hide the system one:\n%s", text)
	}
	// Another conversation only sees the system skills.
	_, other := turnContext(t, s, "c2")
	if !strings.Contains(other, "system review") || strings.Contains(other, "session review") {
		t.Fatalf("other conversation:\n%s", other)
	}

	list, err := s.ListSkills(context.Background(), connect.NewRequest(&skillsv1.ListSkillsRequest{ConversationId: "c1"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, sk := range list.Msg.GetSystem() {
		if sk.GetName() == "review" && !sk.GetShadowed() {
			t.Fatal("system review should be marked shadowed in c1")
		}
		if sk.GetName() == "deploy" && sk.GetShadowed() {
			t.Fatal("deploy is not shadowed")
		}
	}

	// A disabled session skill does not hide the system one.
	if _, err := s.SetSkillEnabled(context.Background(), connect.NewRequest(&skillsv1.SetSkillEnabledRequest{
		Scope: sess, ConversationId: "c1", Name: "review", Enabled: false,
	})); err != nil {
		t.Fatal(err)
	}
	if _, text := turnContext(t, s, "c1"); !strings.Contains(text, "system review") {
		t.Fatalf("disabled session skill must not hide the system one:\n%s", text)
	}
}

func TestFingerprintChangesAndEmptyListSaysSo(t *testing.T) {
	s := newTestStore(t)
	fp0, _ := turnContext(t, s, "c1")
	if fp0 != "" {
		t.Fatalf("no skills = empty fingerprint, got %q", fp0)
	}
	create(t, s, sys, "", "alpha", "first")
	fp1, _ := turnContext(t, s, "c1")
	fp1b, _ := turnContext(t, s, "c1")
	if fp1 == "" || fp1 != fp1b {
		t.Fatalf("stable non-empty fingerprint expected: %q %q", fp1, fp1b)
	}
	if _, err := s.SetSkillEnabled(context.Background(), connect.NewRequest(&skillsv1.SetSkillEnabledRequest{Scope: sys, Name: "alpha"})); err != nil {
		t.Fatal(err)
	}
	fp2, text := turnContext(t, s, "c1")
	if fp2 != "" || !strings.Contains(text, "No Vantaloom skills") {
		t.Fatalf("disabled all: fp=%q text=%s", fp2, text)
	}
}

func TestNamesAndConflicts(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	for _, bad := range []string{"", "Upper", "has space", "-lead", strings.Repeat("a", 33)} {
		_, err := s.CreateSkill(ctx, connect.NewRequest(&skillsv1.CreateSkillRequest{Scope: sys, Name: bad, Description: "d"}))
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Fatalf("name %q: want InvalidArgument, got %v", bad, err)
		}
	}
	create(t, s, sys, "", "ok-1", "d")
	_, err := s.CreateSkill(ctx, connect.NewRequest(&skillsv1.CreateSkillRequest{Scope: sys, Name: "ok-1", Description: "d"}))
	if connect.CodeOf(err) != connect.CodeAlreadyExists {
		t.Fatalf("duplicate: %v", err)
	}
	_, err = s.CreateSkill(ctx, connect.NewRequest(&skillsv1.CreateSkillRequest{Scope: sess, Name: "x", Description: "d"}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("session scope without conversation: %v", err)
	}
	_, err = s.CreateSkill(ctx, connect.NewRequest(&skillsv1.CreateSkillRequest{Scope: sys, Name: "nodesc"}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("missing description: %v", err)
	}
}

func TestImportCopiesFolderAndReadsFrontmatter(t *testing.T) {
	s := newTestStore(t)
	src := filepath.Join(t.TempDir(), "Some Folder")
	if err := os.MkdirAll(filepath.Join(src, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	md := "---\r\nname: pdf-tools\r\ndescription: >\r\n  Work with PDF\r\n  files.\r\nlicense: MIT\r\n---\r\n\r\nBody"
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "scripts", "run.py"), []byte("print(1)"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := s.ImportSkill(context.Background(), connect.NewRequest(&skillsv1.ImportSkillRequest{Scope: sess, ConversationId: "c1", SourceDir: src}))
	if err != nil {
		t.Fatal(err)
	}
	sk := res.Msg.GetSkill()
	if sk.GetName() != "pdf-tools" || sk.GetDescription() != "Work with PDF files." || sk.GetError() != "" {
		t.Fatalf("imported: %+v", sk)
	}
	if _, err := os.Stat(filepath.Join(sk.GetDir(), "scripts", "run.py")); err != nil {
		t.Fatalf("helper file not copied: %v", err)
	}
	// Folder without SKILL.md.
	_, err = s.ImportSkill(context.Background(), connect.NewRequest(&skillsv1.ImportSkillRequest{Scope: sys, SourceDir: t.TempDir()}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("no SKILL.md: %v", err)
	}
	// Delete.
	if _, err := s.DeleteSkill(context.Background(), connect.NewRequest(&skillsv1.DeleteSkillRequest{Scope: sess, ConversationId: "c1", Name: "pdf-tools"})); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sk.GetDir()); !os.IsNotExist(err) {
		t.Fatalf("not deleted: %v", err)
	}
}

func TestBrokenSkillIsListedButNotOffered(t *testing.T) {
	s := newTestStore(t)
	dir := filepath.Join(s.systemDir, "broken")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("no header"), 0o644); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListSkills(context.Background(), connect.NewRequest(&skillsv1.ListSkillsRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Msg.GetSystem()) != 1 || list.Msg.GetSystem()[0].GetError() == "" {
		t.Fatalf("broken skill should be listed with an error: %+v", list.Msg.GetSystem())
	}
	if fp, _ := turnContext(t, s, ""); fp != "" {
		t.Fatal("broken skill must not be offered")
	}
}
