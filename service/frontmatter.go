package service

import (
	"strings"
)

type skillFrontmatter struct {
	name        string
	description string
}

// parseFrontmatter reads `name` and `description` from the YAML header of a SKILL.md (between the leading `---`
// lines): plain or quoted scalars, and `|` / `>` blocks folded into one line. Other keys are ignored.
func parseFrontmatter(content string) skillFrontmatter {
	text := strings.ReplaceAll(strings.TrimPrefix(content, string(rune(0xFEFF))), "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return skillFrontmatter{}
	}
	body := text[4:]
	end := strings.Index(body, "\n---")
	if end < 0 {
		return skillFrontmatter{}
	}
	lines := strings.Split(body[:end], "\n")
	var fm skillFrontmatter
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if line == "" || line[0] == ' ' || line[0] == '\t' || line[0] == '#' {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if value == "|" || value == ">" || value == "|-" || value == ">-" {
			var parts []string
			for i+1 < len(lines) && (lines[i+1] == "" || lines[i+1][0] == ' ' || lines[i+1][0] == '\t') {
				i++
				if p := strings.TrimSpace(lines[i]); p != "" {
					parts = append(parts, p)
				}
			}
			value = strings.Join(parts, " ")
		} else {
			value = unquoteScalar(value)
		}
		switch strings.TrimSpace(key) {
		case "name":
			fm.name = value
		case "description":
			fm.description = value
		}
	}
	return fm
}

func unquoteScalar(v string) string {
	if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
		inner := v[1 : len(v)-1]
		if v[0] == '\'' {
			return strings.ReplaceAll(inner, "''", "'")
		}
		return strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(inner)
	}
	return v
}

// renderSkillMD writes a new skill's SKILL.md: the header with name and description, then the body.
func renderSkillMD(name, description, body string) string {
	desc := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(description)
	var b strings.Builder
	b.WriteString("---\nname: ")
	b.WriteString(name)
	b.WriteString("\ndescription: \"")
	b.WriteString(desc)
	b.WriteString("\"\n---\n\n")
	b.WriteString(strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n")))
	b.WriteString("\n")
	return b.String()
}
