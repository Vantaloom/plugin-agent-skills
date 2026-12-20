// Package service implements builtin.agent-skills: Vantaloom's own skills in two scopes — system
// (<data>/agent-skills/skills, every conversation) and session (the conversation folder's capabilities/skills) —
// and the turn context that lists the enabled ones to the agent (turn_context.go).
package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"connectrpc.com/connect"

	acphostv1 "vantaloom.dev/proto/gen/vantaloom/plugins/acp_host/v1"
	skillsv1 "vantaloom.dev/proto/gen/vantaloom/plugins/agent_skills/v1"
	"vantaloom.dev/proto/gen/vantaloom/plugins/agent_skills/v1/agent_skillsv1connect"
)

const (
	skillFileName       = "SKILL.md"
	sessionSkillsDir    = "skills"
	sessionDisabledFile = "skills-disabled.json"
	maxSkillFileBytes   = 1 << 20
)

var skillNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

var (
	errBadName          = errors.New("技能名只能用小写字母、数字和 -，1–32 个字")
	errNeedConv         = errors.New("会话级技能要给会话 id")
	errBadScope         = errors.New("范围只能是系统级或会话级")
	errSkillExists      = errors.New("同一范围里已经有同名技能")
	errSkillNotFound    = errors.New("没有这个技能")
	errSkillReadOnlyExt = errors.New("外部智能体目录里的技能为原地只读引用，不能在这里删除（可关闭右侧启用开关，或在原目录删除）")
	errBadSkillSource   = errors.New("要导入的文件夹里没有 SKILL.md")
)

// Store is the AgentSkillsService handler.
type Store struct {
	agent_skillsv1connect.UnimplementedAgentSkillsServiceHandler

	systemDir      string // <data>/agent-skills/skills
	systemDisabled string // <data>/agent-skills/disabled.json
	sessions       SessionDirs
	external       ExternalSourceClient

	mu sync.Mutex // serializes local disk writes (never held across external RPCs)
}

func NewStore(dataDir string, sessions SessionDirs) (*Store, error) {
	return NewStoreWithExternal(dataDir, sessions, nil)
}

func NewStoreWithExternal(dataDir string, sessions SessionDirs, external ExternalSourceClient) (*Store, error) {
	root := filepath.Join(dataDir, "agent-skills")
	dir := filepath.Join(root, "skills")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Store{
		systemDir:      dir,
		systemDisabled: filepath.Join(root, "disabled.json"),
		sessions:       sessions,
		external:       external,
	}, nil
}

// listScope reads every skill folder of one scope, sorted by name.
func listScope(d scopeDirs) ([]*skillsv1.Skill, error) {
	entries, err := os.ReadDir(d.skillsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	disabled, err := readDisabled(d.disabledFile)
	if err != nil {
		return nil, err
	}
	var out []*skillsv1.Skill
	for _, e := range entries {
		if !e.IsDir() || !skillNamePattern.MatchString(e.Name()) {
			continue
		}
		dir := filepath.Join(d.skillsDir, e.Name())
		sk := &skillsv1.Skill{
			Name:        e.Name(),
			Scope:       d.scope,
			Dir:         dir,
			SkillMdPath: filepath.Join(dir, skillFileName),
			Enabled:     !disabled[e.Name()],
		}
		raw, err := readLimited(sk.GetSkillMdPath())
		if err != nil {
			sk.Error = err.Error()
		} else {
			fm := parseFrontmatter(raw)
			sk.Description = fm.description
			if strings.TrimSpace(fm.description) == "" {
				sk.Error = "SKILL.md 没有 description"
			}
		}
		out = append(out, sk)
	}
	return out, nil
}

// effectiveSkills is what an agent in this conversation is told about: enabled, valid skills, a session skill
// hiding the system skill of the same name. `excl` omits system skills the running agent reads natively.
func (s *Store) effectiveSkills(ctx context.Context, convID string, excl nativeExclusion) ([]*skillsv1.Skill, error) {
	sys, err := s.listSystemSkills(ctx, excl)
	if err != nil {
		return nil, err
	}
	var sess []*skillsv1.Skill
	if strings.TrimSpace(convID) != "" {
		d, err := s.dirsFor(ctx, skillsv1.SkillScope_SKILL_SCOPE_SESSION, convID)
		if err != nil {
			return nil, err
		}
		if sess, err = listScope(d); err != nil {
			return nil, err
		}
		for _, sk := range sess {
			sk.Source = "vantaloom"
			sk.Sources = []string{"vantaloom"}
			sk.OriginName = sk.GetName()
		}
	}
	usable := func(sk *skillsv1.Skill) bool { return sk.GetEnabled() && sk.GetError() == "" }
	hidden := map[string]bool{}
	var out []*skillsv1.Skill
	for _, sk := range sess {
		if usable(sk) {
			hidden[sk.GetName()] = true
			out = append(out, sk)
		}
	}
	for _, sk := range sys {
		if usable(sk) && !hidden[sk.GetName()] {
			out = append(out, sk)
		}
	}
	slices.SortFunc(out, func(a, b *skillsv1.Skill) int { return strings.Compare(a.GetName(), b.GetName()) })
	return out, nil
}

func skillsErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errBadName), errors.Is(err, errNeedConv), errors.Is(err, errBadScope), errors.Is(err, errBadSkillSource):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, errSkillExists):
		return connect.NewError(connect.CodeAlreadyExists, err)
	case errors.Is(err, errSkillReadOnlyExt):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, errSkillNotFound), errors.Is(err, fs.ErrNotExist):
		return connect.NewError(connect.CodeNotFound, err)
	default:
		var ce *connect.Error
		if errors.As(err, &ce) {
			return err
		}
		return connect.NewError(connect.CodeInternal, err)
	}
}

func (s *Store) ListSkills(ctx context.Context, req *connect.Request[skillsv1.ListSkillsRequest]) (*connect.Response[skillsv1.ListSkillsResponse], error) {
	// The exclusion here is the official subscription's (acp-host officialSkillFolders): see ListSkillsRequest.
	sys, err := s.listSystemSkills(ctx, nativeExclusion{
		source: req.Msg.GetExcludeSource(),
		track:  acphostv1.AgentTrackMode_AGENT_TRACK_MODE_OFFICIAL_SUBSCRIPTION,
	})
	if err != nil {
		return nil, skillsErr(err)
	}
	res := &skillsv1.ListSkillsResponse{System: sys}
	if convID := strings.TrimSpace(req.Msg.GetConversationId()); convID != "" {
		d, err := s.dirsFor(ctx, skillsv1.SkillScope_SKILL_SCOPE_SESSION, convID)
		if err != nil {
			return nil, skillsErr(err)
		}
		sess, err := listScope(d)
		if err != nil {
			return nil, skillsErr(err)
		}
		for _, sk := range sess {
			sk.Source = "vantaloom"
			sk.Sources = []string{"vantaloom"}
			sk.OriginName = sk.GetName()
		}
		res.Session = sess
		hiding := map[string]bool{}
		for _, sk := range sess {
			if sk.GetEnabled() && sk.GetError() == "" {
				hiding[sk.GetName()] = true
			}
		}
		for _, sk := range sys {
			sk.Shadowed = hiding[sk.GetName()]
		}
	}
	return connect.NewResponse(res), nil
}

func (s *Store) findSkill(d scopeDirs, name string) (*skillsv1.Skill, error) {
	list, err := listScope(d)
	if err != nil {
		return nil, err
	}
	for _, sk := range list {
		if sk.GetName() == name {
			return sk, nil
		}
	}
	return nil, errSkillNotFound
}

func (s *Store) CreateSkill(ctx context.Context, req *connect.Request[skillsv1.CreateSkillRequest]) (*connect.Response[skillsv1.CreateSkillResponse], error) {
	m := req.Msg
	name := strings.TrimSpace(m.GetName())
	if !skillNamePattern.MatchString(name) {
		return nil, skillsErr(errBadName)
	}
	desc := strings.Join(strings.Fields(m.GetDescription()), " ")
	if desc == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("技能要有描述（智能体按描述判断什么时候用它）"))
	}
	d, err := s.dirsFor(ctx, m.GetScope(), m.GetConversationId())
	if err != nil {
		return nil, skillsErr(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Join(d.skillsDir, name)
	if _, err := os.Stat(dir); err == nil {
		return nil, skillsErr(errSkillExists)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, skillsErr(err)
	}
	content := renderSkillMD(name, desc, m.GetBody())
	if err := os.WriteFile(filepath.Join(dir, skillFileName), []byte(content), 0o644); err != nil {
		_ = os.RemoveAll(dir)
		return nil, skillsErr(err)
	}
	sk, err := s.findSkill(d, name)
	if err != nil {
		return nil, skillsErr(err)
	}
	return connect.NewResponse(&skillsv1.CreateSkillResponse{Skill: sk}), nil
}

func (s *Store) ImportSkill(ctx context.Context, req *connect.Request[skillsv1.ImportSkillRequest]) (*connect.Response[skillsv1.ImportSkillResponse], error) {
	m := req.Msg
	src := filepath.Clean(strings.TrimSpace(m.GetSourceDir()))
	if src == "." || !filepath.IsAbs(src) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("要给技能文件夹的绝对路径"))
	}
	raw, err := readLimited(filepath.Join(src, skillFileName))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, skillsErr(errBadSkillSource)
		}
		return nil, skillsErr(err)
	}
	fm := parseFrontmatter(raw)
	if strings.TrimSpace(fm.description) == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("SKILL.md 没有 description"))
	}
	name := strings.TrimSpace(fm.name)
	if name == "" {
		name = filepath.Base(src)
	}
	if !skillNamePattern.MatchString(name) {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("%w（技能名 %q）", errBadName, name))
	}
	d, err := s.dirsFor(ctx, m.GetScope(), m.GetConversationId())
	if err != nil {
		return nil, skillsErr(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dst := filepath.Join(d.skillsDir, name)
	if _, err := os.Stat(dst); err == nil {
		return nil, skillsErr(errSkillExists)
	}
	if insideDir(dst, src) || insideDir(src, dst) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("不能从技能目录自己里面导入"))
	}
	if err := copyTree(src, dst); err != nil {
		_ = os.RemoveAll(dst)
		return nil, skillsErr(err)
	}
	sk, err := s.findSkill(d, name)
	if err != nil {
		return nil, skillsErr(err)
	}
	return connect.NewResponse(&skillsv1.ImportSkillResponse{Skill: sk}), nil
}

func (s *Store) DeleteSkill(ctx context.Context, req *connect.Request[skillsv1.DeleteSkillRequest]) (*connect.Response[skillsv1.DeleteSkillResponse], error) {
	m := req.Msg
	name := strings.TrimSpace(m.GetName())
	if !skillNamePattern.MatchString(name) {
		return nil, skillsErr(errBadName)
	}
	d, err := s.dirsFor(ctx, m.GetScope(), m.GetConversationId())
	if err != nil {
		return nil, skillsErr(err)
	}
	var sysSnap []*skillsv1.Skill
	if m.GetScope() == skillsv1.SkillScope_SKILL_SCOPE_SYSTEM {
		if sysSnap, err = s.listSystemSkills(ctx, nativeExclusion{}); err != nil {
			return nil, skillsErr(err)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Join(d.skillsDir, name)
	if _, err := os.Stat(dir); err != nil {
		for _, sk := range sysSnap {
			if sk.GetName() == name && sk.GetReadOnly() {
				return nil, skillsErr(errSkillReadOnlyExt)
			}
		}
		return nil, skillsErr(errSkillNotFound)
	}
	if err := os.RemoveAll(dir); err != nil {
		return nil, skillsErr(err)
	}
	disabled, err := readDisabled(d.disabledFile)
	if err != nil {
		return nil, skillsErr(err)
	}
	if disabled[name] {
		delete(disabled, name)
		if err := writeDisabled(d.disabledFile, disabled); err != nil {
			return nil, skillsErr(err)
		}
	}
	return connect.NewResponse(&skillsv1.DeleteSkillResponse{}), nil
}

func (s *Store) SetSkillEnabled(ctx context.Context, req *connect.Request[skillsv1.SetSkillEnabledRequest]) (*connect.Response[skillsv1.SetSkillEnabledResponse], error) {
	m := req.Msg
	name := strings.TrimSpace(m.GetName())
	if !skillNamePattern.MatchString(name) {
		return nil, skillsErr(errBadName)
	}
	d, err := s.dirsFor(ctx, m.GetScope(), m.GetConversationId())
	if err != nil {
		return nil, skillsErr(err)
	}
	if m.GetScope() == skillsv1.SkillScope_SKILL_SCOPE_SYSTEM {
		// Fetch external synced skills OUTSIDE s.mu so no 5s ConnectRPC ever runs under mutex!
		sys, err := s.listSystemSkills(ctx, nativeExclusion{})
		if err != nil {
			return nil, skillsErr(err)
		}
		var target *skillsv1.Skill
		for _, sk := range sys {
			if sk.GetName() == name {
				target = sk
				break
			}
		}
		if target == nil {
			return nil, skillsErr(errSkillNotFound)
		}
		s.mu.Lock()
		disabled, err := readDisabled(d.disabledFile)
		if err == nil {
			disabled[name] = !m.GetEnabled()
			err = writeDisabled(d.disabledFile, disabled)
		}
		s.mu.Unlock()
		if err != nil {
			return nil, skillsErr(err)
		}
		target.Enabled = m.GetEnabled()
		return connect.NewResponse(&skillsv1.SetSkillEnabledResponse{Skill: target}), nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.findSkill(d, name); err != nil {
		return nil, skillsErr(err)
	}
	disabled, err := readDisabled(d.disabledFile)
	if err != nil {
		return nil, skillsErr(err)
	}
	disabled[name] = !m.GetEnabled()
	if err := writeDisabled(d.disabledFile, disabled); err != nil {
		return nil, skillsErr(err)
	}
	sk, err := s.findSkill(d, name)
	if err != nil {
		return nil, skillsErr(err)
	}
	return connect.NewResponse(&skillsv1.SetSkillEnabledResponse{Skill: sk}), nil
}
