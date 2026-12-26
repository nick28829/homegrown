package garden

import (
	"strings"
	"testing"
)

func TestSurvives(t *testing.T) {
	server := func(site string, voter, alive bool) NodeStatus {
		return NodeStatus{Node: Node{Site: site}, Voter: voter, Alive: alive, Report: Report{ControlReady: voter}}
	}
	for _, tc := range []struct {
		name  string
		nodes []NodeStatus
		want  string
	}{
		{"two", []NodeStatus{server("a", true, true), server("a", false, true)}, "needs at least 3 servers"},
		{"three", []NodeStatus{server("a", true, true), server("a", true, true), server("a", true, true)}, "any one server."},
		{"three sites", []NodeStatus{server("a", true, true), server("b", true, true), server("c", true, true)}, "whole site"},
		{"one away", []NodeStatus{server("a", true, true), server("a", true, false), server("a", true, true)}, "losing another server"},
		{"third never came", []NodeStatus{server("a", true, true), server("a", false, true), server("a", false, false)}, "too few"},
		{"five", []NodeStatus{server("a", true, true), server("a", true, true), server("a", true, true), server("b", true, true), server("b", true, true)}, "any 2 servers."},
	} {
		if got := Survives(Status{Nodes: tc.nodes}); !strings.Contains(got, tc.want) || tc.want[len(tc.want)-1] == '.' && !strings.HasSuffix(got, tc.want) {
			t.Errorf("%s: %s", tc.name, got)
		}
	}
}
