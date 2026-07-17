package main

import (
	"context"
	"testing"
)

func TestRunHeadlessSubcommandIgnoresDesktopLaunch(t *testing.T) {
	handled, err := runHeadlessSubcommand(context.Background(), nil)
	if err != nil {
		t.Fatalf("runHeadlessSubcommand() error = %v", err)
	}
	if handled {
		t.Fatal("runHeadlessSubcommand() handled normal desktop launch")
	}
}

func TestRunHeadlessSubcommandRecognizesTeamMCPBeforeStartingBridge(t *testing.T) {
	t.Setenv("OPEN_TICKETS_TEAM_MCP_ADDR", "")
	t.Setenv("OPEN_TICKETS_TEAM_MCP_TOKEN", "")

	handled, err := runHeadlessSubcommand(context.Background(), []string{"team-mcp"})
	if !handled {
		t.Fatal("runHeadlessSubcommand() did not handle team-mcp")
	}
	if err == nil {
		t.Fatal("runHeadlessSubcommand() error = nil, want missing bridge environment error")
	}
}
