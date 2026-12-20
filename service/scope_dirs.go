package service

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	skillsv1 "vantaloom.dev/proto/gen/vantaloom/plugins/agent_skills/v1"
)

// scopeDirs is where one scope keeps its skills and its disabled list.
type scopeDirs struct {
	scope        skillsv1.SkillScope
	skillsDir    string
	disabledFile string
}

func (s *Store) dirsFor(ctx context.Context, scope skillsv1.SkillScope, convID string) (scopeDirs, error) {
	switch scope {
	case skillsv1.SkillScope_SKILL_SCOPE_SYSTEM:
		return scopeDirs{scope: scope, skillsDir: s.systemDir, disabledFile: s.systemDisabled}, nil
	case skillsv1.SkillScope_SKILL_SCOPE_SESSION:
		if strings.TrimSpace(convID) == "" {
			return scopeDirs{}, errNeedConv
		}
		if s.sessions == nil {
			return scopeDirs{}, errors.New("session-files is unavailable")
		}
		capDir, err := s.sessions.CapabilitiesDir(ctx, convID)
		if err != nil {
			return scopeDirs{}, err
		}
		return scopeDirs{
			scope:        scope,
			skillsDir:    filepath.Join(capDir, sessionSkillsDir),
			disabledFile: filepath.Join(capDir, sessionDisabledFile),
		}, nil
	default:
		return scopeDirs{}, errBadScope
	}
}
