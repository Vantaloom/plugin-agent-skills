package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"connectrpc.com/connect"

	acphostv1 "vantaloom.dev/proto/gen/vantaloom/plugins/acp_host/v1"
	"vantaloom.dev/proto/gen/vantaloom/plugins/acp_host/v1/acp_hostv1connect"
	skillsv1 "vantaloom.dev/proto/gen/vantaloom/plugins/agent_skills/v1"
)

// TurnContext lists the conversation's usable skills to its agent (acp-host appends the text to the next user
// message when the fingerprint differs from what that agent process was last told).
type TurnContext struct {
	acp_hostv1connect.UnimplementedAgentTurnContextServiceHandler
	Store *Store
}

func (t TurnContext) ProvideTurnContext(ctx context.Context, req *connect.Request[acphostv1.ProvideTurnContextRequest]) (*connect.Response[acphostv1.ProvideTurnContextResponse], error) {
	skills, err := t.Store.effectiveSkills(ctx, req.Msg.GetConversationId(), nativeExclusion{
		source: req.Msg.GetExcludeSource(),
		track:  req.Msg.GetTrackMode(),
	})
	if err != nil {
		return nil, skillsErr(err)
	}
	fp, text := skillsTurnContext(skills)
	named, err := namedSkillsText(skills, req.Msg.GetPromptText())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	dirs := make([]string, 0, len(skills))
	for _, sk := range skills {
		dirs = append(dirs, sk.GetDir())
	}
	// The listed skills' folders: the agent reads SKILL.md and what it points at there (also with Vantaloom's own
	// file tools, which otherwise stay in the workspace).
	return connect.NewResponse(&acphostv1.ProvideTurnContextResponse{Fingerprint: fp, Text: text, TurnText: named, ReadableDirs: dirs}), nil
}

// skillsTurnContext is the fingerprint and the block for one list of skills; an empty list has an empty
// fingerprint and a block saying the earlier list no longer applies.
func skillsTurnContext(skills []*skillsv1.Skill) (string, string) {
	if len(skills) == 0 {
		return "", "<vantaloom_skills>\nNo Vantaloom skills are available any more; ignore any list given earlier.\n</vantaloom_skills>"
	}
	h := sha256.New()
	var b strings.Builder
	b.WriteString("<vantaloom_skills>\n")
	b.WriteString("Skills available in this conversation (managed by Vantaloom, shared by every agent; this list replaces any earlier one). ")
	b.WriteString("When a task matches a skill's description, first read its SKILL.md with your file-reading tool and follow it; ")
	b.WriteString("paths it mentions are relative to the skill's folder.\n")
	for _, sk := range skills {
		scope := "system"
		if sk.GetScope() == skillsv1.SkillScope_SKILL_SCOPE_SESSION {
			scope = "conversation"
		}
		line := "- " + sk.GetName() + " (" + scope + "): " + sk.GetDescription() + "\n  " + sk.GetSkillMdPath() + "\n"
		b.WriteString(line)
		h.Write([]byte(line))
	}
	b.WriteString("</vantaloom_skills>")
	return hex.EncodeToString(h.Sum(nil))[:16], b.String()
}
