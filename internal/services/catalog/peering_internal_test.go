package catalog

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/mtn/terraform-provider-mtncloud/internal/client"
)

func TestPeeringRouterNames(t *testing.T) {
	idx := routerIndex{{ID: 1, Name: "edge"}, {ID: 2, Name: "dup"}, {ID: 3, Name: "dup"}, {ID: 4, Name: "12"}}
	for ref, want := range map[string]string{"edge": "1", "1": "1", "dup": "use the ID", "9": "no router with ID 9", "nope": "no router named"} {
		id, err := idx.resolve(ref)
		got := ""
		if err != nil {
			got = err.Error()
		} else if id == 1 {
			got = "1"
		}
		if !strings.Contains(got, want) {
			t.Errorf("resolve(%q) = %q, want %q", ref, got, want)
		}
	}
	// A name of only digits is never a name: "12" is router 12, not router 4.
	if _, err := idx.resolve("12"); err == nil {
		t.Error(`resolve("12") found router 4 by name`)
	}
	if _, err := idx.resolveAll([]string{"edge", "1"}); err == nil || !strings.Contains(err.Error(), "same router") {
		t.Errorf("resolveAll(edge, 1) = %v, want same router", err)
	}

	g := &client.PeeringGroup{Routers: []client.PeeringRouter{{ID: 1, Name: "edge"}, {ID: 2, Name: "dup"}, {ID: 5, Name: "late"}}}
	var got []string
	spelled([]string{"edge", "dup"}, g, append(idx, &client.Router{ID: 5, Name: "late"})).ElementsAs(context.Background(), &got, false)
	slices.Sort(got)
	// edge keeps its name; dup now names two routers, so router 2 is written as its ID; 5 was added elsewhere.
	if want := []string{"2", "5", "edge"}; !slices.Equal(got, want) {
		t.Errorf("spelled = %q, want %q", got, want)
	}

	for _, c := range []struct {
		hub  string
		refs []string
		in   bool
	}{
		{"dup", []string{"2", "edge"}, true}, // shared name, still one of the group's routers
		{"dup", []string{"dup", "edge"}, true},
		{"2", []string{"dup", "edge"}, true},
		{"3", []string{"2", "edge"}, false}, // router 3 isn't in the group
		{"gone", []string{"2", "edge"}, false},
	} {
		if _, in := hubOf(c.hub, c.refs, idx); in != c.in {
			t.Errorf("hubOf(%q, %q) = %v, want %v", c.hub, c.refs, in, c.in)
		}
	}
	// Which router: only one the state value means alone. A shared name left in state can't say.
	for _, c := range []struct {
		hub  string
		refs []string
		id   int64
	}{
		{"dup", []string{"2", "edge"}, 2},
		{"2", []string{"dup", "edge"}, 0},
		{"dup", []string{"dup", "edge"}, 0},
		{"edge", []string{"dup", "1"}, 1},
	} {
		if id, _ := hubOf(c.hub, c.refs, idx); id != c.id {
			t.Errorf("hubOf(%q, %q) router = %d, want %d", c.hub, c.refs, id, c.id)
		}
	}
}

// MTN's refusal for a group whose hub has left, in both wordings (before and since 2026-12-08).
func TestHubLeftRefusal(t *testing.T) {
	for msg, want := range map[string]bool{
		"group 'core' is hub and spoke but its hub router has left it; delete the group and create it again":              true,
		"group 'core' is hub and spoke but its hub router has left it; order Delete for this group, then create it again": true,
		"router 9601 is already in group 'core'. No changes were made.":                                                   false,
	} {
		if got := hubLeftRefusal(msg); got != want {
			t.Errorf("hubLeftRefusal(%q) = %v, want %v", msg, got, want)
		}
	}
}
