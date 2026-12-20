package service

import (
	"context"
	"strings"
	"testing"

	"connectrpc.com/connect"

	acphostv1 "vantaloom.dev/proto/gen/vantaloom/plugins/acp_host/v1"
	skillsv1 "vantaloom.dev/proto/gen/vantaloom/plugins/agent_skills/v1"
)

// H9: `/skill:name` in a message gives that skill's whole SKILL.md (body, folder) for this turn; a name that is not a
// usable skill here, or too many, fails it; a message naming none gets nothing extra.
func TestNamedSkillsComeWholeForThisTurn(t *testing.T) {
	s := newTestStore(t)
	create(t, s, sys, "", "review", "Review a change")
	create(t, s, sess, "c1", "deploy", "Deploy it")
	create(t, s, sys, "", "off", "Switched off")
	if _, err := s.SetSkillEnabled(context.Background(), connect.NewRequest(&skillsv1.SetSkillEnabledRequest{Scope: sys, Name: "off", Enabled: false})); err != nil {
		t.Fatal(err)
	}
	ask := func(prompt string) (*acphostv1.ProvideTurnContextResponse, error) {
		res, err := TurnContext{Store: s}.ProvideTurnContext(context.Background(), connect.NewRequest(&acphostv1.ProvideTurnContextRequest{ConversationId: "c1", PromptText: prompt}))
		if err != nil {
			return nil, err
		}
		return res.Msg, nil
	}

	res, err := ask("/skill:review 看看这个改动，然后 /skill:deploy，再 /skill:review 一次")
	if err != nil {
		t.Fatal(err)
	}
	turn := res.GetTurnText()
	if strings.Count(turn, "<vantaloom_skill ") != 2 || !strings.Contains(turn, `name="review"`) || !strings.Contains(turn, `name="deploy"`) ||
		!strings.Contains(turn, "Do the thing.") || strings.Contains(turn, "description:") || !strings.Contains(turn, "follow it for this turn") {
		t.Fatalf("turn text:\n%s", turn)
	}
	if res.GetText() == "" || res.GetFingerprint() == "" {
		t.Fatal("the skill list still comes as before")
	}

	if res, err := ask("no skills named, just a path a/skill:x and mail@skill:y"); err != nil || res.GetTurnText() != "" {
		t.Fatalf("nothing named: %+v %v", res, err)
	}
	for _, bad := range []string{"/skill:off please", "/skill:nope", "/skill:review /skill:deploy /skill:a1 /skill:a2 /skill:a3"} {
		if _, err := ask(bad); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Fatalf("%q: %v", bad, err)
		}
	}
}

func TestSkillBodyDropsTheHeader(t *testing.T) {
	if got := skillBody("---\nname: x\ndescription: y\n---\n\n# Steps\n1. go\n"); got != "\n# Steps\n1. go\n" {
		t.Fatalf("%q", got)
	}
	if got := skillBody("# no header"); got != "# no header" {
		t.Fatalf("%q", got)
	}
}
