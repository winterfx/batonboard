package daemonrt

import (
	"context"
	"strings"
	"time"

	"github.com/winterfx/batonboard/backend-go/internal/capabilities"
	"github.com/winterfx/batonboard/backend-go/pkg/agentkind"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// plannerPluginGatesFromInstalled converts an installed-plugins list into an
// all-false gate table for a codex planner run. Returns nil when installed is
// empty (same semantics as no gate management needed).
func plannerPluginGatesFromInstalled(installed []string) map[string]bool {
	if len(installed) == 0 {
		return nil
	}
	gates := make(map[string]bool, len(installed))
	for _, k := range installed {
		gates[k] = false
	}
	return gates
}

// plannerPluginGates returns an all-false gate table for a codex planner run:
// every installed plugin is explicitly disabled so no skills bias the planner.
// Returns nil when caps is nil, when kind is not codex, or when nothing is
// installed (nil gates = same semantics as codexPluginGates(nil, nil)).
func plannerPluginGates(caps *capabilities.Service, kind string) map[string]bool {
	if caps == nil || kind != protocol.HarnessCodex {
		return nil
	}
	installed, err := caps.InstalledCodexPlugins()
	if err != nil || len(installed) == 0 {
		return nil
	}
	return plannerPluginGatesFromInstalled(installed)
}

// plannerDisallowedTools strips the agentic tools from a claude planner run:
// routing is "read the prompt, answer with JSON" and needs no tools at all.
// Combined with MaxTurns=1 this stops the failure mode where the planner
// treats the embedded user request as work to investigate (spawning subagents
// until the RPC times out). Both "Agent" and "Task" are listed because the
// subagent tool has carried either name across claude CLI versions; unknown
// names are ignored. Codex ignores the list (see Run.DisallowedTools).
var plannerDisallowedTools = []string{
	"Agent", "Task", "Bash", "BashOutput", "Read", "Glob", "Grep",
	"WebFetch", "WebSearch", "TodoWrite",
}

// runAgentPlan is chat mode's built-in task router: a one-shot agent run in
// the conversation workspace that allocates a multi-agent request into ordered
// per-agent sub-tasks. It loads NO settings (--setting-sources "") so no
// plugins/role bias the planner, uses ReadOnly mode so it can't mutate the
// workspace, caps claude runs at a single turn with no agentic tools (routing
// is one prompt → one JSON answer), and returns the model's raw output for
// the server to parse. Bounded by a short timeout — planning is a single
// turn, and a slow planner only delays the whole batch (the server degrades
// to serial @-order on failure).
//
// For codex planner runs, plannerPluginGates builds an all-false gate table
// from caps so that every installed codex plugin is explicitly disabled —
// preventing plugin skills from biasing the plan output. Claude planner runs
// receive nil PluginGates (unchanged behavior).
func runAgentPlan(ctx context.Context, reg *agentkind.Registry, caps *capabilities.Service, req protocol.ReqAgentPlan) protocol.RespAgentPlan {
	if strings.TrimSpace(req.Prompt) == "" {
		return protocol.RespAgentPlan{Error: "empty plan prompt"}
	}

	kind := protocol.NormalizeHarness(req.Harness)
	backend, err := reg.Lookup(kind)
	if err != nil {
		return protocol.RespAgentPlan{Error: err.Error()}
	}

	cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	emptyStr := ""
	run := agentkind.Run{
		AgentKind:       kind,
		WorkingDir:      req.WorkspacePath,
		Prompt:          req.Prompt,
		Model:           req.Model,
		ReadOnly:        true,
		MaxTurns:        "1",
		DisallowedTools: plannerDisallowedTools,
		SettingSources:  &emptyStr,
		PluginGates:     plannerPluginGates(caps, kind),
	}

	var collected strings.Builder
	var planErr string

	emit := func(ev protocol.TaskEvent) {
		switch ev.Kind {
		case protocol.TaskEventText:
			collected.WriteString(ev.Content)
		case protocol.TaskEventDone:
			if ev.Status == "failed" {
				if ev.Content != "" {
					planErr = ev.Content
				} else {
					planErr = "plan run failed"
				}
			}
		}
	}

	if execErr := backend.Execute(cctx, run, emit); execErr != nil {
		if planErr == "" {
			planErr = "plan run failed: " + execErr.Error()
		}
		return protocol.RespAgentPlan{Error: planErr}
	}
	if planErr != "" {
		return protocol.RespAgentPlan{Error: planErr}
	}
	return protocol.RespAgentPlan{Output: collected.String()}
}
