package service

import (
	"fmt"
	"regexp"
	"strings"

	skillsv1 "vantaloom.dev/proto/gen/vantaloom/plugins/agent_skills/v1"
)

// Skills the user names in a message (H9, as the old composer did): `/skill:<name>` anywhere in it makes that skill's
// whole SKILL.md part of this turn, with the instruction to follow it — not just the list entry the agent may or
// may not open. At most maxNamedSkills per message; a name that is not one of this conversation's usable skills fails
// the turn (said, not ignored). The grammar is the composer's (apps/workbench/shared/prompt-token-parse.ts).

var namedSkillRe = regexp.MustCompile(`(^|\s)/skill:([a-zA-Z0-9_-]+)`)

const maxNamedSkills = 4

// NamedSkills are the skill names a message names, in order, each once.
func NamedSkills(prompt string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range namedSkillRe.FindAllStringSubmatch(prompt, -1) {
		if !seen[m[2]] {
			seen[m[2]] = true
			out = append(out, m[2])
		}
	}
	return out
}

// namedSkillsText is the block for the skills a message names ("" when it names none).
func namedSkillsText(skills []*skillsv1.Skill, prompt string) (string, error) {
	names := NamedSkills(prompt)
	if len(names) == 0 {
		return "", nil
	}
	if len(names) > maxNamedSkills {
		return "", fmt.Errorf("一条消息最多点名 %d 个技能，这条点了 %d 个", maxNamedSkills, len(names))
	}
	byName := map[string]*skillsv1.Skill{}
	for _, sk := range skills {
		byName[sk.GetName()] = sk
	}
	var b strings.Builder
	for _, name := range names {
		sk := byName[name]
		if sk == nil {
			return "", fmt.Errorf("这个会话里没有能用的技能「%s」（没有、已停用或 SKILL.md 读不出来）", name)
		}
		content, err := readLimited(sk.GetSkillMdPath())
		if err != nil {
			return "", fmt.Errorf("读不了技能「%s」的 SKILL.md：%w", name, err)
		}
		b.WriteString("\n\n<vantaloom_skill name=\"" + name + "\">\n")
		b.WriteString("The user named this skill (skill:" + name + ") for this message: follow it for this turn. ")
		b.WriteString("Its folder is " + sk.GetDir() + " — paths in it are relative to that folder.\n\n")
		b.WriteString(strings.TrimSpace(skillBody(content)))
		b.WriteString("\n</vantaloom_skill>")
	}
	return strings.TrimSpace(b.String()), nil
}

// skillBody is SKILL.md without its YAML header.
func skillBody(content string) string {
	text := strings.ReplaceAll(strings.TrimPrefix(content, string(rune(0xFEFF))), "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return text
	}
	rest := text[4:]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return text
	}
	rest = rest[end+4:]
	return strings.TrimPrefix(strings.TrimLeft(rest, "-"), "\n")
}
