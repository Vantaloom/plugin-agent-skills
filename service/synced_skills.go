package service

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"

	commonv1 "vantaloom.dev/proto/gen/vantaloom/common/v1"
	acphostv1 "vantaloom.dev/proto/gen/vantaloom/plugins/acp_host/v1"
	"vantaloom.dev/proto/gen/vantaloom/plugins/acp_host/v1/acp_hostv1connect"
	skillsv1 "vantaloom.dev/proto/gen/vantaloom/plugins/agent_skills/v1"
	"vantaloom.dev/sdk/go/acp/adapterkit"
	"vantaloom.dev/sdk/go/fsutil"
	"vantaloom.dev/sdk/go/plugin"
)

// ExternalSourceClient is the subset of AcpHostService used to read adapters' registered user-level skill folders.
type ExternalSourceClient interface {
	ListAgentContextSources(context.Context, *connect.Request[acphostv1.ListAgentContextSourcesRequest]) (*connect.Response[acphostv1.ListAgentContextSourcesResponse], error)
}

var _ ExternalSourceClient = (acp_hostv1connect.AcpHostServiceClient)(nil)

type externalSkillCandidate struct {
	baseSlug      string
	assignedName  string
	originName    string
	dir           string
	skillMdPath   string
	primarySource string
	sources       []string
	// modesBySource: per source, the tracks in which that agent reads this folder natively (its own report).
	modesBySource map[string][]acphostv1.AgentTrackMode
}

// nativeExclusion: the running agent loads one agent's user-level skills by itself and cannot be stopped (H12:
// Antigravity). Leave out what that agent reads natively in this track — the source's own modes say where (R1: an
// isolated --gemini-dir still reads ~/.agents/skills, but not ~/.gemini/config/skills).
type nativeExclusion struct {
	source string
	track  acphostv1.AgentTrackMode
}

// excludes: the excluded agent reads this candidate natively in the track. A source that reports no modes is taken
// to read it everywhere (it declared it keeps its own skills).
func (e nativeExclusion) excludes(c *externalSkillCandidate) bool {
	src := strings.TrimSpace(e.source)
	if src == "" {
		return false
	}
	modes, ok := c.modesBySource[src]
	if !ok {
		return false
	}
	return len(modes) == 0 || slices.Contains(modes, e.track)
}

// listSystemSkills merges Vantaloom's own system skills with user-level skills registered by synced ACP adapters (H12).
//   - acp-host switched off: nothing to sync from, Vantaloom's own skills only. Any other failure is an error (no silent
//     drop of the synced skills); one adapter failing is reported on its own row by acp-host and its skills are absent.
//   - Stable deterministic disambiguation: names are assigned across the FULL synced set BEFORE the exclusion so an
//     external skill's identifier (`<slug>` or `<slug>--<source>`) and its disabled state NEVER shift across views.
func (s *Store) listSystemSkills(ctx context.Context, excl nativeExclusion) ([]*skillsv1.Skill, error) {
	own, err := listScope(scopeDirs{
		scope:        skillsv1.SkillScope_SKILL_SCOPE_SYSTEM,
		skillsDir:    s.systemDir,
		disabledFile: s.systemDisabled,
	})
	if err != nil {
		return nil, err
	}
	ownDirs := map[string]bool{}
	slugCounts := map[string]int{}
	taken := map[string]bool{}
	for _, sk := range own {
		sk.Source = "vantaloom"
		sk.Sources = []string{"vantaloom"}
		sk.OriginName = sk.GetName()
		sk.ReadOnly = false
		ownDirs[fsutil.CanonicalWorkspacePath(sk.GetDir())] = true
		slugCounts[sk.GetName()]++
		taken[sk.GetName()] = true
	}
	if s.external == nil {
		return own, nil
	}

	lCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	res, err := s.external.ListAgentContextSources(lCtx, connect.NewRequest(&acphostv1.ListAgentContextSourcesRequest{
		Meta: &commonv1.CommandMeta{TargetNodeId: "local"},
	}))
	cancel()
	if err != nil {
		if plugin.IsCapabilityUnavailable(err) {
			return own, nil
		}
		return nil, fmt.Errorf("list the agents' user-level skills: %w", err)
	}

	var extOrder []string
	byDir := map[string]*externalSkillCandidate{}
	for _, agent := range res.Msg.GetAgents() {
		if !agent.GetSyncEnabled() {
			continue
		}
		rtID := strings.TrimSpace(agent.GetRuntimeId())
		if rtID == "" || rtID == "vantaloom" {
			continue
		}
		for _, src := range agent.GetSources() {
			if src.GetKind() != "skill" || strings.EqualFold(src.GetScope(), "system") {
				continue
			}
			mdPath := filepath.Clean(strings.TrimSpace(src.GetPath()))
			if mdPath == "" || mdPath == "." {
				continue
			}
			dir := filepath.Dir(mdPath)
			dKey := fsutil.CanonicalWorkspacePath(dir)
			if dKey == "" || ownDirs[dKey] {
				continue
			}
			if existing, ok := byDir[dKey]; ok {
				if !slices.Contains(existing.sources, rtID) {
					existing.sources = append(existing.sources, rtID)
				}
				existing.modesBySource[rtID] = append(existing.modesBySource[rtID], src.GetModes()...)
				continue
			}
			origin := strings.TrimSpace(src.GetName())
			if origin == "" {
				origin = filepath.Base(dir)
			}
			slug := adapterkit.SlugifyExternalName(origin)
			if slug == "" {
				slug = adapterkit.SlugifyExternalName(filepath.Base(dir))
			}
			if slug == "" {
				continue
			}
			byDir[dKey] = &externalSkillCandidate{
				baseSlug:      slug,
				originName:    origin,
				dir:           dir,
				skillMdPath:   mdPath,
				primarySource: rtID,
				sources:       []string{rtID},
				modesBySource: map[string][]acphostv1.AgentTrackMode{rtID: slices.Clone(src.GetModes())},
			}
			extOrder = append(extOrder, dKey)
			slugCounts[slug]++
		}
	}
	if len(extOrder) == 0 {
		return own, nil
	}

	// Step 1 (P0-02): Assign deterministic names across ALL synced external skills BEFORE applying the exclusion.
	for _, dKey := range extOrder {
		cand := byDir[dKey]
		name := adapterkit.DisambiguatedExternalName(
			cand.baseSlug,
			cand.primarySource,
			slugCounts[cand.baseSlug] > 1,
			func(n string) bool { return taken[n] },
		)
		for taken[name] {
			name = adapterkit.DisambiguatedExternalName(name, "2", true, func(n string) bool { return taken[n] })
		}
		taken[name] = true
		cand.assignedName = name
	}

	disabled, err := readDisabled(s.systemDisabled)
	if err != nil {
		return nil, err
	}

	// Step 2: Apply the exclusion only when constructing the returned view.
	out := slices.Clone(own)
	for _, dKey := range extOrder {
		cand := byDir[dKey]
		if excl.excludes(cand) {
			continue
		}
		sk := &skillsv1.Skill{
			Name:        cand.assignedName,
			OriginName:  cand.originName,
			Scope:       skillsv1.SkillScope_SKILL_SCOPE_SYSTEM,
			Dir:         cand.dir,
			SkillMdPath: cand.skillMdPath,
			Enabled:     !disabled[cand.assignedName],
			Source:      cand.primarySource,
			Sources:     slices.Clone(cand.sources),
			ReadOnly:    true,
		}
		raw, rErr := readLimited(cand.skillMdPath)
		if rErr != nil {
			sk.Error = rErr.Error()
		} else {
			fm := parseFrontmatter(raw)
			sk.Description = fm.description
			if strings.TrimSpace(fm.description) == "" {
				sk.Error = "SKILL.md 没有 description"
			}
		}
		out = append(out, sk)
	}
	slices.SortFunc(out, func(a, b *skillsv1.Skill) int { return strings.Compare(a.GetName(), b.GetName()) })
	return out, nil
}
