package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// pcxStore fakes MTN's network peering workflow (catalog item pcx-peer) with the rules of its
// script, PcxPeering.sh: a router can't join a group it is in, the hub can't leave, an order takes
// at most 20 routers, and a group left with fewer than 2 routers is dissolved. It keeps the
// pcx-group:<group> labels on the networks of every member router, as the script does. Router
// 96NN has network 97NN.
type pcxStore struct {
	mu          sync.Mutex
	groups      map[string]*pcxGroup
	orders      []map[string]any // each order's config, in order
	next        int64
	items       map[int64]string // order ID -> "success" or "error"
	failures    map[int64]string // order ID -> the failed run's last lines
	failNext    string           // when set, the next order fails with this, changing nothing
	addFails    bool             // every add order fails (after a create made the group)
	removeFails bool             // every remove order fails
	// sneak, when set, is a group made in the console just before the next order runs.
	sneak string
	// hubGone: the workflow finds the hub gone while the labels still show it (its peering port
	// removed, labels not yet rewritten).
	hubGone bool
	// deleted routers no longer exist (an admin deleted them).
	deleted map[int64]bool
	// names gives a router another name than router-96NN.
	names map[int64]string
}

type pcxGroup struct {
	design  string
	hub     int64
	members []int64
}

func newPCXStore() *pcxStore {
	return &pcxStore{groups: map[string]*pcxGroup{}, next: 9900, items: map[int64]string{}, failures: map[int64]string{}}
}

func (s *pcxStore) handles(path string) bool {
	return path == "/api/catalog/orders" || strings.HasPrefix(path, "/api/catalog/items/") ||
		strings.HasPrefix(path, "/api/job-executions/") || path == "/api/networks" || path == "/api/networks/routers"
}

func routerIDs(v any) []int64 {
	var out []int64
	list, _ := v.([]any)
	for _, x := range list {
		f, _ := x.(float64)
		out = append(out, int64(f))
	}
	return out
}

// run applies one order like the workflow: "" when it succeeded, else the reason.
func (s *pcxStore) run(cfg map[string]any) string {
	if s.failNext != "" {
		why := s.failNext
		s.failNext = ""
		return why
	}
	if s.sneak != "" {
		s.groups[s.sneak] = &pcxGroup{design: "mesh", members: []int64{9629, 9630}}
		s.sneak = ""
	}
	action, _ := cfg["pcxAction"].(string)
	name, _ := cfg["pcxGroup"].(string)
	routers := routerIDs(cfg["pcxRouters"])
	if len(routers) > 20 {
		return "at most 20 routers per order"
	}
	g := s.groups[name]
	switch action {
	case "create":
		name, _ = cfg["pcxNewGroup"].(string)
		if s.groups[name] != nil {
			return fmt.Sprintf("group '%s' already exists; use Add to put routers in it", name)
		}
		if len(routers) < 2 {
			return "create needs at least 2 routers"
		}
		ng := &pcxGroup{design: cfg["pcxDesign"].(string), members: routers}
		if ng.design == "hub" {
			hub, _ := strconv.ParseInt(fmt.Sprint(cfg["pcxHub"]), 10, 64)
			if !slices.Contains(routers, hub) {
				return "the hub is not one of the routers you chose"
			}
			ng.hub = hub
		}
		s.groups[name] = ng
		return ""
	case "add", "remove", "delete":
		if g == nil {
			return fmt.Sprintf("group '%s' does not exist", name)
		}
		// Since 2026-12-08 the workflow deletes such a group; it refuses the rest.
		if action != "delete" && g.design == "hub" && (!slices.Contains(g.members, g.hub) || s.hubGone) {
			return fmt.Sprintf("group '%s' is hub and spoke but its hub router has left it; order Delete for this group, then create it again", name)
		}
	default:
		return "unknown action"
	}
	switch action {
	case "add":
		if s.addFails {
			return "router 9699 serves a network you do not own"
		}
		for _, r := range routers {
			if slices.Contains(g.members, r) {
				return fmt.Sprintf("router %d is already in group '%s'", r, name)
			}
		}
		if len(g.members)+len(routers) > 29 {
			return "a group holds at most 29 routers"
		}
		g.members = append(g.members, routers...)
	case "remove":
		if s.removeFails {
			return "router 9602 is used by a route you added by hand; remove that route first"
		}
		for _, r := range routers {
			if !slices.Contains(g.members, r) {
				return fmt.Sprintf("router %d is not in group '%s'", r, name)
			}
			if r == g.hub {
				return "the hub can't leave its group"
			}
		}
		g.members = slices.DeleteFunc(g.members, func(r int64) bool { return slices.Contains(routers, r) })
		if len(g.members) < 2 {
			delete(s.groups, name)
		}
	case "delete":
		delete(s.groups, name)
	}
	return ""
}

func (s *pcxStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	reply := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	item := func(id int64) map[string]any {
		return map[string]any{"id": id, "type": map[string]any{"id": 84, "name": "MTN Network Peering"}, "status": "ORDERED",
			"refType": "Workflow", "execution": map[string]any{"id": id + 1000, "status": s.items[id]}}
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/catalog/orders":
		var body struct {
			Order struct {
				Items []struct {
					Config map[string]any `json:"config"`
				} `json:"items"`
			} `json:"order"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		cfg := body.Order.Items[0].Config
		s.orders = append(s.orders, cfg)
		s.next++
		s.items[s.next] = "success"
		if why := s.run(cfg); why != "" {
			s.items[s.next] = "error"
			s.failures[s.next] = "\nPeering failed: " + why + "\nNo changes were made."
		}
		reply(map[string]any{"success": true, "order": map[string]any{"items": []any{item(s.next)}}})
	case strings.HasPrefix(r.URL.Path, "/api/catalog/items/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/api/catalog/items/"), 10, 64)
		reply(map[string]any{"item": item(id)})
	case strings.HasPrefix(r.URL.Path, "/api/job-executions/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/api/job-executions/"), 10, 64)
		reply(map[string]any{"jobExecution": map[string]any{"process": map[string]any{"events": []any{
			map[string]any{"status": "failed", "output": "Network peering for Acme" + s.failures[id-1000]}}}}})
	case r.URL.Path == "/api/networks":
		var nets []any
		for rid := int64(9601); rid <= 9630; rid++ {
			var labels []string
			for name, g := range s.groups {
				if slices.Contains(g.members, rid) {
					labels = append(labels, "pcx-group:"+name)
				}
			}
			nets = append(nets, map[string]any{"id": rid + 100, "name": fmt.Sprint("net-", rid), "labels": append(labels, "app")})
		}
		reply(map[string]any{"networks": nets, "meta": map[string]any{"total": len(nets)}})
	case r.URL.Path == "/api/networks/routers":
		var rs []any
		for rid := int64(9601); rid <= 9630; rid++ {
			if s.deleted[rid] {
				continue
			}
			name := fmt.Sprint("router-", rid)
			if n := s.names[rid]; n != "" {
				name = n
			}
			rs = append(rs, map[string]any{"id": rid, "name": name,
				"interfaces": []any{map[string]any{"network": map[string]any{"id": rid + 100}}}})
		}
		reply(map[string]any{"networkRouters": rs, "meta": map[string]any{"total": len(rs)}})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// actions lists the orders placed since from, as "action routers" (routers sorted).
func (s *pcxStore) actions(from int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, cfg := range s.orders[from:] {
		rs := routerIDs(cfg["pcxRouters"])
		out = append(out, strings.TrimSpace(fmt.Sprint(cfg["pcxAction"], " ", strings.Trim(fmt.Sprint(rs), "[]"))))
	}
	return out
}

func (s *pcxStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.orders)
}

func (s *pcxStore) edit(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn()
}

func pcxFakes(t *testing.T) (*fakeAPI, *pcxStore) {
	t.Helper()
	f := newFakeAPI(t)
	s := newPCXStore()
	f.extra, f.extraFor = s, s.handles
	return f, s
}

func expectOrders(s *pcxStore, from *int, want ...string) resource.TestCheckFunc {
	return func(*terraform.State) error {
		got := s.actions(*from)
		*from = s.count()
		if !slices.Equal(got, want) {
			return fmt.Errorf("orders\n got %q\nwant %q", got, want)
		}
		return nil
	}
}

// A full-mesh group is created, changed in place (routers added before others are removed),
// repaired after changes made outside Terraform, imported and destroyed.
func TestNetworkPeering(t *testing.T) {
	f, s := pcxFakes(t)
	cfg := func(body string) string {
		return f.providerConfig() + "resource \"mtncloud_network_peering\" \"core\" {\n  name = \"core\"\n" + body + "\n}\n"
	}
	from := 0
	planned := func(a plancheck.ResourceActionType) resource.ConfigPlanChecks {
		return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction("mtncloud_network_peering.core", a)}}
	}
	empty := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(),
		Steps: []resource.TestStep{
			// The workflow's rules, refused at plan time.
			{Config: cfg(`routers = ["9601"]`), PlanOnly: true, ExpectError: regexp.MustCompile(`(?s)routers.*at least 2`)},
			{Config: strings.Replace(cfg(`routers = ["9601", "9602"]`), `name = "core"`, `name = "Core-"`, 1), PlanOnly: true,
				ExpectError: regexp.MustCompile(`(?s)1 to 20 lowercase letters`)},
			{Config: cfg("design = \"hub_and_spoke\"\n  routers = [\"9601\", \"9602\"]\n"), PlanOnly: true,
				ExpectError: regexp.MustCompile(`Hub router missing`)},
			{Config: cfg("routers = [\"9601\", \"9602\"]\n  hub = \"9601\"\n"), PlanOnly: true,
				ExpectError: regexp.MustCompile(`Hub needs hub_and_spoke`)},
			{Config: cfg("design = \"hub_and_spoke\"\n  routers = [\"9601\", \"9602\"]\n  hub = \"9603\"\n"), PlanOnly: true,
				ExpectError: regexp.MustCompile(`Hub not in the group`)},
			// A name not found at plan time may be a router the same apply creates: the plan goes
			// through, and the apply stops before any order if it still isn't there.
			{Config: cfg(`routers = ["9601", "abc"]`), PlanOnly: true, ExpectNonEmptyPlan: true},
			{Config: cfg(`routers = ["9601", "abc"]`), ExpectError: regexp.MustCompile(`(?s)Unknown router.*no router named "abc"`)},
			{Config: cfg(`routers = ["9601", "96999"]`), PlanOnly: true, ExpectError: regexp.MustCompile(`no router with ID 96999`)},
			{
				Config: cfg(`routers = ["9602", "9601"]`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("mtncloud_network_peering.core", "id", "core"),
					resource.TestCheckResourceAttr("mtncloud_network_peering.core", "design", "full_mesh"),
					func(*terraform.State) error {
						s.mu.Lock()
						defer s.mu.Unlock()
						got, _ := json.Marshal(s.orders[0])
						if want := `{"pcxAction":"create","pcxDesign":"mesh","pcxNewGroup":"core","pcxRouters":[9601,9602]}`; string(got) != want {
							return fmt.Errorf("create order\n got %s\nwant %s", got, want)
						}
						return nil
					},
					expectOrders(s, &from, "create 9601 9602"),
				),
			},
			{Config: cfg(`routers = ["9602", "9601"]`), ConfigPlanChecks: empty},
			// One router in, one out: the add goes first, so the group never drops below 2.
			{Config: cfg(`routers = ["9601", "9603"]`), ConfigPlanChecks: planned(plancheck.ResourceActionUpdate),
				Check: expectOrders(s, &from, "add 9603", "remove 9602")},
			{Config: cfg(`routers = ["9601", "9603"]`), ConfigPlanChecks: empty},
			// A router taken out in the console is added back.
			{PreConfig: func() { s.edit(func() { s.groups["core"].members = append(s.groups["core"].members, 9604) }) },
				Config: cfg(`routers = ["9601", "9603"]`), ConfigPlanChecks: planned(plancheck.ResourceActionUpdate),
				Check: expectOrders(s, &from, "remove 9604")},
			// A group deleted in the console is created again.
			{PreConfig: func() { s.edit(func() { delete(s.groups, "core") }) },
				Config: cfg(`routers = ["9601", "9603"]`), ConfigPlanChecks: planned(plancheck.ResourceActionCreate),
				Check: expectOrders(s, &from, "create 9601 9603")},
			// Import by name. Design and hub can't be read: the first apply adopts them, no orders.
			{ResourceName: "mtncloud_network_peering.core", ImportState: true, ImportStateId: "core", ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{"design"}, Config: cfg(`routers = ["9601", "9603"]`)},
			{Config: cfg(`routers = ["9601", "9603"]`), ConfigPlanChecks: empty, Check: expectOrders(s, &from)},
		},
		CheckDestroy: func(*terraform.State) error {
			if got := s.actions(from); !slices.Equal(got, []string{"delete"}) {
				return fmt.Errorf("destroy orders %q, want one delete", got)
			}
			if s.groups["core"] != nil {
				return fmt.Errorf("group still exists")
			}
			return nil
		},
	})
}

// A hub-and-spoke group of 25 routers takes two orders, the hub in the first. A new hub, or a hub
// that left the group outside Terraform, recreates it.
func TestNetworkPeering_HubAndSpoke(t *testing.T) {
	f, s := pcxFakes(t)
	routers := func(n int) string {
		var ids []string
		for i := 1; i <= n; i++ {
			ids = append(ids, strconv.Quote(fmt.Sprint(9600+i)))
		}
		return "[" + strings.Join(ids, ", ") + "]"
	}
	cfg := func(hub string) string {
		return f.providerConfig() + "resource \"mtncloud_network_peering\" \"hub\" {\n  name = \"hub\"\n  design = \"hub_and_spoke\"\n" +
			"  routers = " + routers(25) + "\n  hub = \"" + hub + "\"\n}\n"
	}
	from := 0
	routersFrom := func(ranges ...int) string {
		var ids []string
		for i := 0; i < len(ranges); i += 2 {
			for n := ranges[i]; n <= ranges[i+1]; n++ {
				ids = append(ids, strconv.Quote(fmt.Sprint(9600+n)))
			}
		}
		return "[" + strings.Join(ids, ", ") + "]"
	}
	hubCfgOf := func(routers string) string {
		return f.providerConfig() + "resource \"mtncloud_network_peering\" \"hub\" {\n  name = \"hub\"\n  design = \"hub_and_spoke\"\n" +
			"  routers = " + routers + "\n  hub = \"9601\"\n}\n"
	}
	hubCfg := func() string { return hubCfgOf(routersFrom(1, 20, 26, 30)) }
	newHub := strings.Replace(hubCfgOf(routersFrom(2, 20, 26, 30)), `hub = "9601"`, `hub = "9602"`, 1)
	replace := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
		plancheck.ExpectResourceAction("mtncloud_network_peering.hub", plancheck.ResourceActionDestroyBeforeCreate)}}
	first := "create 9625 9601 9602 9603 9604 9605 9606 9607 9608 9609 9610 9611 9612 9613 9614 9615 9616 9617 9618 9619"
	second := "add 9620 9621 9622 9623 9624"
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(),
		Steps: []resource.TestStep{
			{Config: cfg("9625"), Check: resource.ComposeAggregateTestCheckFunc(
				expectOrders(s, &from, first, second),
				func(*terraform.State) error {
					s.mu.Lock()
					defer s.mu.Unlock()
					if g := s.groups["hub"]; g == nil || g.hub != 9625 || len(g.members) != 25 || s.orders[0]["pcxHub"] != "9625" || s.orders[0]["pcxDesign"] != "hub" {
						return fmt.Errorf("group %+v, first order %v", g, s.orders[0])
					}
					return nil
				})},
			{Config: cfg("9625"), ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
			// A new hub can only be chosen by creating the group again.
			{Config: cfg("9601"), ConfigPlanChecks: replace, Check: expectOrders(s, &from, "delete",
				"create 9601 9602 9603 9604 9605 9606 9607 9608 9609 9610 9611 9612 9613 9614 9615 9616 9617 9618 9619 9620", "add 9621 9622 9623 9624 9625")},
			// A swap of 5 routers in a group of 25: adding first would make 30, so one goes first.
			{Config: hubCfg(),
				Check: expectOrders(s, &from, "remove 9621", "add 9626 9627 9628 9629 9630", "remove 9622 9623 9624 9625")},
			// The hub shows in none of your networks but its router still exists: its networks may only
			// have been unplugged (it is still the hub in the cloud), so nothing is replaced; the plan
			// warns. Here it has really left: putting it back is refused, with the advice to replace...
			{PreConfig: func() { s.edit(func() { hubLeaves(s.groups["hub"]) }) }, Config: hubCfg(),
				ExpectError: regexp.MustCompile(`(?s)Peering group lost its hub.*apply\s+-replace`)},
			// ...and that advice works (a taint is the same replace as terraform apply -replace).
			{Config: hubCfg(), Taint: []string{"mtncloud_network_peering.hub"}, Check: expectOrders(s, &from, "add 9601", "delete",
				"create 9601 9602 9603 9604 9605 9606 9607 9608 9609 9610 9611 9612 9613 9614 9615 9616 9617 9618 9619 9620",
				"add 9626 9627 9628 9629 9630")},
			{Config: hubCfg(), ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
			// MTN finds the hub gone before the labels show it: the refused order says what to do.
			{PreConfig: func() { s.edit(func() { s.hubGone = true }) }, Config: hubCfgOf(routersFrom(1, 20, 26, 29)),
				ExpectError: regexp.MustCompile(`(?s)Peering group lost its hub.*apply\s+-replace`)},
			// The hub's router was deleted: the plan stops until another hub is chosen...
			{PreConfig: func() {
				s.edit(func() { s.hubGone = false; hubLeaves(s.groups["hub"]); s.deleted = map[int64]bool{9601: true} })
			}, Config: hubCfg(), PlanOnly: true, ExpectError: regexp.MustCompile(`no router with ID 9601`)},
			// ...and then the group is deleted and created again with the new hub.
			// (The refused remove of the step before counts as an order placed.)
			{Config: newHub, ConfigPlanChecks: replace, Check: expectOrders(s, &from, "remove 9630", "delete",
				"create 9602 9603 9604 9605 9606 9607 9608 9609 9610 9611 9612 9613 9614 9615 9616 9617 9618 9619 9620 9626",
				"add 9627 9628 9629 9630")},
			{Config: newHub, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
			// Destroying a group whose hub has left works (the resource taken out of the configuration
			// plans the same delete as terraform destroy).
			{PreConfig: func() { s.edit(func() { hubLeaves(s.groups["hub"]) }) }, Config: f.providerConfig(),
				Check: func(*terraform.State) error {
					s.mu.Lock()
					defer s.mu.Unlock()
					if s.groups["hub"] != nil {
						return fmt.Errorf("group still there: %+v", s.groups["hub"])
					}
					return nil
				}},
		},
	})
}

// hubLeaves takes the hub out of the group, as removing its peering port does.
func hubLeaves(g *pcxGroup) {
	g.members = slices.DeleteFunc(g.members, func(r int64) bool { return r == g.hub })
}

// Failed orders say why in the workflow's words. A failed change keeps the routers the group has;
// a create that failed part way keeps the group in state, so the next apply replaces it.
func TestNetworkPeering_Failures(t *testing.T) {
	f, s := pcxFakes(t)
	cfg := func(name, rs string) string {
		return f.providerConfig() + "resource \"mtncloud_network_peering\" \"g\" {\n  name = \"" + name + "\"\n  routers = " + rs + "\n}\n"
	}
	from := 0
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(),
		Steps: []resource.TestStep{
			// A group of that name exists already: nothing is ordered.
			{PreConfig: func() { s.edit(func() { s.groups["taken"] = &pcxGroup{design: "mesh", members: []int64{9611, 9612}} }) },
				Config: cfg("taken", `["9601", "9602"]`), ExpectError: regexp.MustCompile(`(?s)already have a peering group "taken".*terraform import`),
				Check: expectOrders(s, &from)},
			{Config: cfg("core", `["9601", "09602"]`), PlanOnly: true, ExpectError: regexp.MustCompile(`must be a router ID or name`)},
			// A group of that name made in the console while the order was on its way: refused, and
			// never adopted, so the next apply doesn't delete someone else's group.
			{PreConfig: func() { s.edit(func() { s.sneak = "late" }) },
				Config: cfg("late", `["9601", "9602"]`), ExpectError: regexp.MustCompile(`(?s)already\s+exists.*No\s+changes\s+were\s+made`)},
			{Config: cfg("late", `["9601", "9602"]`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("mtncloud_network_peering.g", plancheck.ResourceActionCreate)}},
				ExpectError: regexp.MustCompile(`already have a peering group "late"`)},
			{PreConfig: func() {
				s.edit(func() {
					if g := s.groups["late"]; g == nil || !slices.Equal(g.members, []int64{9629, 9630}) {
						t.Errorf("the console's group was changed: %+v", g)
					}
					delete(s.groups, "late")
				})
			}, Config: f.providerConfig()},
			// The workflow refuses: its own reason, and nothing in state.
			{PreConfig: func() {
				s.edit(func() { s.failNext = "router First Router already reaches 10.0.0.0/24 through group 'other'" })
			}, Config: cfg("core", `["9601", "9602"]`), ExpectError: regexp.MustCompile(`(?s)already reaches\s+10\.0\.0\.0/24.*No changes were made`)},
			{Config: cfg("core", `["9601", "9602"]`), Check: expectOrders(s, &from, "create 9601 9602", "create 9601 9602", "create 9601 9602")}, // late, refused, made
			// An add refused: the next plan still wants it, and removes nothing yet.
			{PreConfig: func() { s.edit(func() { s.addFails = true }) },
				Config: cfg("core", `["9601", "9603"]`), ExpectError: regexp.MustCompile(`(?s)Unable to add routers.*do\s+not\s+own`)},
			{Config: cfg("core", `["9601", "9603"]`), PlanOnly: true, ExpectNonEmptyPlan: true,
				Check: expectOrders(s, &from, "add 9603")},
			// A create whose second order fails leaves a group: kept, and replaced by the next apply.
			{Config: cfg("core", `["9601", "9602"]`) + `
resource "mtncloud_network_peering" "big" {
  name    = "big"
  routers = ["9601", "9602", "9603", "9604", "9605", "9606", "9607", "9608", "9609", "9610", "9611", "9612", "9613", "9614", "9615", "9616", "9617", "9618", "9619", "9620", "9621"]
}
`, ExpectError: regexp.MustCompile(`Unable to add routers to the peering group`)},
			{PreConfig: func() { s.edit(func() { s.addFails = false }) }, Config: cfg("core", `["9601", "9602"]`) + `
resource "mtncloud_network_peering" "big" {
  name    = "big"
  routers = ["9601", "9602", "9603", "9604", "9605", "9606", "9607", "9608", "9609", "9610", "9611", "9612", "9613", "9614", "9615", "9616", "9617", "9618", "9619", "9620", "9621"]
}
`, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction("mtncloud_network_peering.big", plancheck.ResourceActionReplace)}}},
		},
	})
}

// An update whose add went through but whose remove failed keeps the added router: the next apply
// only orders the remove.
func TestNetworkPeering_PartialUpdate(t *testing.T) {
	f, s := pcxFakes(t)
	cfg := func(rs string) string {
		return f.providerConfig() + "resource \"mtncloud_network_peering\" \"g\" {\n  name = \"core\"\n  routers = " + rs + "\n}\n"
	}
	from := 0
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(),
		Steps: []resource.TestStep{
			{Config: cfg(`["9601", "9602"]`), Check: expectOrders(s, &from, "create 9601 9602")},
			{PreConfig: func() { s.edit(func() { s.removeFails = true }) },
				Config: cfg(`["9601", "9603"]`), ExpectError: regexp.MustCompile(`(?s)Unable to remove routers.*remove\s+that\s+route\s+first`)},
			{PreConfig: func() { s.edit(func() { s.removeFails = false }) },
				Config: cfg(`["9601", "9603"]`), Check: expectOrders(s, &from, "add 9603", "remove 9602", "remove 9602")},
		},
	})
}

// The data sources read groups made anywhere, by name or by a router or network in them (ID or
// name). Router 9605 is in both groups, as a hub of two groups would be.
func TestNetworkPeeringDataSources(t *testing.T) {
	f, s := pcxFakes(t)
	s.groups["edge"] = &pcxGroup{design: "mesh", members: []int64{9612, 9605}}
	s.groups["core"] = &pcxGroup{design: "mesh", members: []int64{9601, 9605}}
	one := func(arg string) string {
		return f.providerConfig() + "data \"mtncloud_network_peering\" \"g\" {\n  " + arg + "\n}\n"
	}
	all := func(arg string) string {
		return f.providerConfig() + "data \"mtncloud_network_peerings\" \"all\" {\n  " + arg + "\n}\n"
	}
	const g, l = "data.mtncloud_network_peering.g", "data.mtncloud_network_peerings.all"
	edge := resource.ComposeAggregateTestCheckFunc(
		resource.TestCheckResourceAttr(g, "id", "edge"),
		resource.TestCheckResourceAttr(g, "name", "edge"),
		resource.TestCheckResourceAttr(g, "routers.#", "2"),
		resource.TestCheckResourceAttr(g, "routers.0.id", "9605"),
		resource.TestCheckResourceAttr(g, "routers.0.name", "router-9605"),
		resource.TestCheckResourceAttr(g, "routers.1.id", "9612"),
		resource.TestCheckResourceAttr(g, "networks.#", "2"),
		resource.TestCheckResourceAttr(g, "networks.1.id", "9712"),
		resource.TestCheckResourceAttr(g, "networks.1.name", "net-9612"),
	)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(),
		Steps: []resource.TestStep{
			{Config: one(`name = "edge"`), Check: edge},
			{Config: one(`router = "router-9612"`), Check: edge},
			{Config: one(`router = "9612"`), Check: edge},
			{Config: one(`network = "net-9612"`), Check: edge},
			{Config: one(`network = "9712"`), Check: edge},
			{Config: one(`network = "9701"`), Check: resource.TestCheckResourceAttr(g, "name", "core")},
			{Config: one(`router = "9605"`), ExpectError: regexp.MustCompile(`(?s)More than one peering group.*router "9605": core, edge`)},
			{Config: one(`name = "nope"`), ExpectError: regexp.MustCompile(`(?s)no peering group named "nope".*Your groups: core, edge`)},
			{Config: one(`router = "router-9620"`), ExpectError: regexp.MustCompile(`no peering group with router "router-9620"`)},
			{Config: one("name = \"edge\"\n  router = \"9612\""), ExpectError: regexp.MustCompile(`(?i)Invalid Attribute Combination`)},
			{Config: all(""), Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(l, "names.#", "2"),
				resource.TestCheckResourceAttr(l, "names.0", "core"),
				resource.TestCheckResourceAttr(l, "groups.1.name", "edge"),
				resource.TestCheckResourceAttr(l, "groups.0.routers.0.id", "9601"),
				resource.TestCheckResourceAttr(l, "groups.0.networks.0.name", "net-9601"),
			)},
			{Config: all(`router = "9605"`), Check: resource.TestCheckResourceAttr(l, "names.#", "2")},
			{Config: all(`network = "net-9612"`), Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(l, "names.#", "1"), resource.TestCheckResourceAttr(l, "names.0", "edge"))},
			{Config: all(`router = "router-9620"`), Check: resource.TestCheckResourceAttr(l, "names.#", "0")},
		},
	})
}

// Routers and the hub can be written by name or ID, mixed. Names resolve at plan time, state keeps
// them as written, and only a real change of routers places an order.
func TestNetworkPeering_RouterNames(t *testing.T) {
	f, s := pcxFakes(t)
	s.names = map[int64]string{9603: "dup", 9604: "dup"}
	cfg := func(routers, hub string) string {
		body := "  name = \"core\"\n  routers = " + routers + "\n"
		if hub != "" {
			body += "  design = \"hub_and_spoke\"\n  hub = \"" + hub + "\"\n"
		}
		return f.providerConfig() + "resource \"mtncloud_network_peering\" \"core\" {\n" + body + "}\n"
	}
	from := 0
	const a = "mtncloud_network_peering.core"
	empty := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
	// later stands for a router made in the same apply: its ID is unknown at plan time.
	const later = "resource \"terraform_data\" \"x\" {\n  input = \"9602\"\n}\n"
	update := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(a, plancheck.ResourceActionUpdate)}}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(),
		Steps: []resource.TestStep{
			{Config: cfg(`["router-9601", "dup"]`, ""), PlanOnly: true,
				ExpectError: regexp.MustCompile(`2 routers are named "dup" \(IDs 9603, 9604\): use the ID`)},
			{Config: cfg(`["9601", "router-9601", "9602"]`, ""), PlanOnly: true,
				ExpectError: regexp.MustCompile(`"9601" and "router-9601" are the same router`)},
			{Config: cfg(`["router-9601", "9602"]`, "router-9605"), PlanOnly: true, ExpectError: regexp.MustCompile(`Hub not in the group`)},
			// A hub name that matches no router stops the create before any order, with the real reason.
			{Config: cfg(`["router-9601", "9602"]`, "routr-9601"), ExpectError: regexp.MustCompile(`no router named "routr-9601"`)},
			// Hub by name, the same router listed by ID: one hub, sent as its ID, in the first order.
			{Config: cfg(`["router-9602", "9601"]`, "router-9601"), Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckTypeSetElemAttr(a, "routers.*", "9601"),
				resource.TestCheckTypeSetElemAttr(a, "routers.*", "router-9602"),
				expectOrders(s, &from, "create 9601 9602"),
				func(*terraform.State) error {
					s.mu.Lock()
					defer s.mu.Unlock()
					if s.orders[0]["pcxHub"] != "9601" || s.groups["core"].hub != 9601 {
						return fmt.Errorf("hub sent %v, group %+v", s.orders[0]["pcxHub"], s.groups["core"])
					}
					return nil
				})},
			{Config: cfg(`["router-9602", "9601"]`, "router-9601"), ConfigPlanChecks: empty},
			// The same routers written the other way: state follows, no order.
			{Config: cfg(`["9602", "router-9601"]`, "router-9601"), Check: expectOrders(s, &from)},
			{Config: cfg(`["9602", "router-9601"]`, "router-9601"), ConfigPlanChecks: empty},
			// A router added in the console shows by ID, and is removed.
			{PreConfig: func() { s.edit(func() { s.groups["core"].members = append(s.groups["core"].members, 9606) }) },
				RefreshState: true, ExpectNonEmptyPlan: true, Check: resource.TestCheckTypeSetElemAttr(a, "routers.*", "9606")},
			{Config: cfg(`["9602", "router-9601"]`, "router-9601"), Check: expectOrders(s, &from, "remove 9606")},
			// A router by name joins.
			{Config: cfg(`["9602", "router-9601", "router-9607"]`, "router-9601"), Check: expectOrders(s, &from, "add 9607")},
			{Config: cfg(`["9602", "router-9601", "router-9607"]`, "router-9601"), ConfigPlanChecks: empty},
			// The hub written the other way is the same hub: an update with no order, not a new group.
			{Config: cfg(`["9602", "router-9601", "router-9607"]`, "9601"), ConfigPlanChecks: update, Check: expectOrders(s, &from)},
			{Config: cfg(`["9602", "router-9601", "router-9607"]`, "9601"), ConfigPlanChecks: empty},
			{Config: cfg(`["9602", "router-9601", "router-9607"]`, "router-9601"), ConfigPlanChecks: update, Check: expectOrders(s, &from)},
			// Another router takes the name state holds for a member and for the hub: state writes the
			// member as its ID, the hub hasn't left, and writing the hub by ID is still no new group.
			{PreConfig: func() { s.edit(func() { s.names[9608] = "router-9601" }) },
				Config: cfg(`["9602", "router-9601", "router-9607"]`, "router-9601"), PlanOnly: true,
				ExpectError: regexp.MustCompile(`2 routers are named "router-9601"`)},
			{Config: cfg(`["9602", "9601", "router-9607"]`, "9601"), ConfigPlanChecks: update, Check: resource.ComposeAggregateTestCheckFunc(
				expectOrders(s, &from),
				resource.TestCheckTypeSetElemAttr(a, "routers.*", "9601"),
				resource.TestCheckResourceAttr(a, "hub", "9601"))},
			{Config: cfg(`["9602", "9601", "router-9607"]`, "9601"), ConfigPlanChecks: empty},
			// A mistyped new hub for a group that exists stops the plan: replacing would delete the
			// group first.
			{Config: cfg(`["9602", "9601", "router-9607"]`, "routr-9601"), PlanOnly: true,
				ExpectError: regexp.MustCompile(`(?s)no router named "routr-9601".*use\s+its\s+ID`)},
			// A router whose ID is known only at apply (made in the same apply) plans and applies.
			{Config: cfg(`[terraform_data.x.output, "9601", "router-9607"]`, "9601") + later, Check: expectOrders(s, &from)},
			{Config: cfg(`[terraform_data.x.output, "9601", "router-9607"]`, "9601") + later, ConfigPlanChecks: empty},
		},
	})
}
