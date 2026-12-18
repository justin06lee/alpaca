package tui

import (
	"context"
	"errors"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/justin06lee/alpaca/internal/agent"
	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/settings"
)

// The model may change llama.cpp's settings only on a message the user
// allowed it for: ctrl+x arms the next message, the controls row says so,
// and sending it spends the allowance. Only that message's turn carries the
// settings tools, and a call to them on any other is refused. A change
// still waits for a yes unless the permission mode is yolo.

// toggleSettingsGrant arms or disarms the next message.
func (m *Model) toggleSettingsGrant() tea.Cmd {
	m.settingsArmed = !m.settingsArmed
	if m.settingsArmed {
		return m.setStatus("the model may change llama.cpp settings on your next message — ctrl+x again to take it back", false)
	}
	return m.setStatus("the model may not change settings", false)
}

// requestTools are the tools a request carries: the folder's when the
// model works in one, and the settings tools on a message allowed them.
func (m *Model) requestTools() []client.Tool {
	var tools []client.Tool
	if m.toolsOn() {
		tools = agent.Tools()
	}
	if m.computerOn() {
		tools = append(tools, agent.DeskTools()...)
	}
	if m.settingsGrant && !m.noTools[m.sess.Model] {
		tools = append(tools, agent.SettingsTools()...)
	}
	return tools
}

// planCall plans a call from the model: the settings tools against this
// message's allowance, the rest in the folder.
func (m *Model) planCall(call client.ToolCall) agent.Plan {
	if agent.IsSettingsTool(call.Function.Name) {
		return agent.PlanSettings(call, m.settingsGrant)
	}
	if agent.IsDeskTool(call.Function.Name) {
		return m.planDesk(call)
	}
	if m.work == nil {
		return agent.Refuse(call, errors.New("this chat has no folder to work in; only the settings tools are available"))
	}
	return m.work.Plan(call)
}

// settingsAccess reaches the server's settings for this chat's model.
func (m *Model) settingsAccess() agent.SettingsAccess {
	if m.client == nil {
		return nil
	}
	return chatSettings{c: m.client, model: m.sess.Model}
}

type chatSettings struct {
	c     *client.Client
	model string
}

func (s chatSettings) Settings(ctx context.Context) (settings.View, error) {
	return s.c.Settings(ctx, s.model)
}

func (s chatSettings) UpdateSettings(ctx context.Context, allModels bool, set map[string]string, unset []string) (settings.View, error) {
	model := s.model
	if allModels {
		model = ""
	}
	return s.c.UpdateSettings(ctx, model, set, unset)
}
