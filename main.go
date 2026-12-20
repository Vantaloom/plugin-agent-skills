// Binary `vantaloom-plugin-agent-skills` implements `AgentSkillsService` (`builtin.agent-skills`): Vantaloom's own
// skills, system-level (<data>/agent-skills/skills, shared by every conversation) and session-level (the
// conversation folder's capabilities/skills), and the turn context that lists them to every agent at the next user
// turn (docs/research/v3-roadmap-2026-12/E4-unified-skills-mcp-memory.md).
package main

import (
	"net/http"

	"vantaloom.dev/plugins/agent-skills/service"
	"vantaloom.dev/proto/gen/vantaloom/plugins/acp_host/v1/acp_hostv1connect"
	"vantaloom.dev/proto/gen/vantaloom/plugins/agent_skills/v1/agent_skillsv1connect"
	"vantaloom.dev/proto/gen/vantaloom/plugins/session_files/v1/session_filesv1connect"
	"vantaloom.dev/sdk/go/plugin"
	"vantaloom.dev/sdk/go/transport"
)

func main() {
	plugin.Run("builtin.agent-skills", func(env plugin.RuntimeEnv, _ *plugin.Scope, mux *http.ServeMux) error {
		var sessions service.SessionDirs
		var extSources acp_hostv1connect.AcpHostServiceClient
		if env.KernelURL != "" {
			sessions = service.SessionFilesDirs{
				Client: session_filesv1connect.NewSessionFilesServiceClient(env.CapabilityClient("session.files"), env.KernelURL),
			}
			extSources = acp_hostv1connect.NewAcpHostServiceClient(env.CapabilityClient("acp-host"), env.KernelURL)
		}
		store, err := service.NewStoreWithExternal(env.DataDir, sessions, extSources)
		if err != nil {
			return err
		}
		path, h := agent_skillsv1connect.NewAgentSkillsServiceHandler(store, transport.DefaultHandlerOptions()...)
		mux.Handle(path, h)
		tpath, th := acp_hostv1connect.NewAgentTurnContextServiceHandler(service.TurnContext{Store: store}, transport.DefaultHandlerOptions()...)
		mux.Handle(tpath, th)
		return nil
	})
}
