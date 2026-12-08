package cmd

import (
	"errors"
	"reflect"
	"testing"

	"github.com/rtxnik/workspace-cli/internal/docker"
	"github.com/rtxnik/workspace-cli/internal/output"
)

// TestUpProblem_RouteDegradedNamesWorkspaces: a *docker.RouteFixError from
// the up sequence renders as a degraded-but-running outcome (the proxy DID
// start) with a fact for every failed workspace and fix-routes as the
// remediation -- not as the "Failed to start proxy" screen.
func TestUpProblem_RouteDegradedNamesWorkspaces(t *testing.T) {
	rep := docker.FixRoutesReport{Fixed: 1, Attempted: 3,
		Failures: []string{"my-workspace: exit status 1", "other: exec: no such container"}}
	err := upProblem(rep.Err())
	p, ok := output.ProblemOf(err)
	want := output.Problem{
		Title: "Proxy is up, but workspace routes are degraded (2 of 3 failed)",
		Facts: []output.Fact{{K: "my-workspace", V: "exit status 1"}, {K: "other", V: "exec: no such container"}},
		Steps: []output.Remedy{{Label: "Retry", Cmd: "ws proxy fix-routes"}, {Label: "Diagnose", Cmd: "ws proxy doctor"}},
	}
	if !ok || !reflect.DeepEqual(p, want) {
		t.Errorf("the root would print %+v; want %+v", p, want)
	}
	var rf *docker.RouteFixError
	if !errors.As(err, &rf) {
		t.Error("the route-fix error is hidden behind the Problem")
	}
}

// TestUpProblem_StartFailureCarriesTheCause: any other failure is a start
// failure whose cause is the error, then the failed step's last lines.
func TestUpProblem_StartFailureCarriesTheCause(t *testing.T) {
	steps := []output.Remedy{
		{Label: "Check config", Cmd: "ws proxy check"},
		{Label: "Initialize config", Cmd: "ws proxy init <proxy-uri>"},
		{Label: "Rebuild image", Cmd: "ws proxy rebuild"},
	}
	for _, c := range []struct {
		name  string
		err   error
		cause string
	}{
		{"a plain error", errors.New("boom"), "boom"},
		{"a failed step with a tail", &output.TaskError{Title: "Starting proxy", Err: errors.New("boom"),
			Tail: []string{"pulling image", "denied"}}, "boom\npulling image\ndenied"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, ok := output.ProblemOf(upProblem(c.err))
			want := output.Problem{Title: "Failed to start proxy", Cause: c.cause, Steps: steps}
			if !ok || !reflect.DeepEqual(p, want) {
				t.Errorf("the root would print %+v; want %+v", p, want)
			}
		})
	}
}

// TestProxyUpReturnsItsProblem: a failed ws proxy up returns the error that
// carries its Problem and leaves the printing to the root. In a pipe the
// bytes are the same whoever prints them; the returned error is not.
func TestProxyUpReturnsItsProblem(t *testing.T) {
	t.Setenv("DOCKER_HOST", "unix:///nonexistent/ws-test/docker.sock")
	err := proxyUpCmd.RunE(proxyUpCmd, nil)
	if p, ok := output.ProblemOf(err); !ok || p.Title != "Failed to start proxy" {
		t.Errorf("ws proxy up returned %v; want the error that carries its Problem, for the root to print", err)
	}
}
