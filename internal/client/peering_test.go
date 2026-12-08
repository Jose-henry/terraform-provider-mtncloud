package client

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// A group's routers are the routers with one of its networks with the label on them; a router with
// several such networks counts once, other labels are ignored, and a group whose networks are on
// no visible router is still listed (shape of a live sub-tenant read, 2026-12-08).
func TestPeeringGroups(t *testing.T) {
	f := newFakeAPI(t)
	f.route("GET", "/api/networks", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"networks":[
			{"id":112,"name":"a","cidr":"10.0.1.0/24","labels":["pcx-group:core","web","pcx-group:core"]},
			{"id":113,"name":"b","labels":["pcx-group:core"]},
			{"id":496,"name":"c","labels":["pcx-group:core","pcx-group:edge"]},
			{"id":497,"name":"d","labels":["pcx-group:lonely"]},
			{"id":500,"name":"e","labels":["pcx-group:"]},
			{"id":501,"name":"f","labels":null}],"meta":{"total":6}}`))
	})
	f.route("GET", "/api/networks/routers", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"networkRouters":[
			{"id":99,"name":"r1","interfaces":[{"network":{"id":112}},{"network":{"id":113}}]},
			{"id":890,"name":"r2","interfaces":[{"network":{"id":496}},{"network":null}]},
			{"id":95,"name":"r3","interfaces":[{"network":{"id":501}}]}],"meta":{"total":3}}`))
	})
	got, err := f.client(t).PeeringGroups(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string][]int64{}
	for name, g := range got {
		ids[name] = g.RouterIDs()
	}
	if want := map[string][]int64{"core": {99, 890}, "edge": {890}, "lonely": {}}; !reflect.DeepEqual(ids, want) {
		t.Errorf("routers = %v, want %v", ids, want)
	}
	core := got["core"]
	// Sorted by name; a network keeps its CIDR.
	if want := []PeeringRouter{{99, "r1"}, {890, "r2"}}; !reflect.DeepEqual(core.Routers, want) {
		t.Errorf("core routers = %+v, want %+v", core.Routers, want)
	}
	if want := []PeeringNetwork{{112, "a", "10.0.1.0/24"}, {113, "b", ""}, {496, "c", ""}}; !reflect.DeepEqual(core.Networks, want) {
		t.Errorf("core networks = %+v, want %+v", core.Networks, want)
	}
	// Found by a router or network, by ID or by name.
	if !core.HasRouter("890") || !core.HasRouter("r1") || core.HasRouter("r3") || !core.HasNetwork("b") || !core.HasNetwork("496") || core.HasNetwork("d") {
		t.Errorf("lookups on core = %+v", core)
	}
}

// Peering orders run one at a time: the workflow has no lock of its own, and a run recalculates
// every group that shares a router with the one it changes.
func TestOrderPeering_OneAtATime(t *testing.T) {
	f := newFakeAPI(t)
	var mu sync.Mutex
	var next, active, most int64
	reads := map[int64]int{}
	f.route("POST", "/api/catalog/orders", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		next++
		id := next
		if active++; active > most {
			most = active
		}
		mu.Unlock()
		_, _ = fmt.Fprintf(w, `{"success":true,"order":{"items":[{"id":%d,"type":{"name":"MTN Network Peering"},"status":"ORDERED"}]}}`, id)
	})
	item := func(w http.ResponseWriter, r *http.Request) {
		var id int64
		_, _ = fmt.Sscan(strings.TrimPrefix(r.URL.Path, "/api/catalog/items/"), &id)
		mu.Lock()
		reads[id]++
		done := reads[id] >= 3 // still running on the first reads
		if done {
			active--
		}
		mu.Unlock()
		status := "running"
		if done {
			status = "success"
		}
		_, _ = fmt.Fprintf(w, `{"item":{"id":%d,"type":{"name":"MTN Network Peering"},"status":"ORDERED","execution":{"id":%d,"status":%q}}}`, id, id+100, status)
	}
	for id := 1; id <= 4; id++ {
		f.route("GET", fmt.Sprint("/api/catalog/items/", id), item)
	}
	c := f.client(t)
	var wg sync.WaitGroup
	var failed atomic.Int32
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			it, err := c.OrderPeering(t.Context(), "MTN Network Peering", map[string]any{"pcxAction": "add", "pcxGroup": fmt.Sprint("g", i)})
			if err != nil || it == nil || it.Execution == nil || it.Execution.Status != "success" {
				failed.Add(1)
			}
		}()
	}
	wg.Wait()
	if failed.Load() != 0 {
		t.Fatalf("%d orders failed", failed.Load())
	}
	if most != 1 {
		t.Errorf("%d peering orders ran at once, want 1", most)
	}
}

// A router's groups come from the labels on the networks it has now: one read of the router and one
// per network. A network gone meanwhile (404) is skipped; any other failure is returned.
func TestRouterPeeringGroups(t *testing.T) {
	f := newFakeAPI(t)
	f.route("GET", "/api/networks/routers/99", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"networkRouter":{"id":99,"name":"r1","interfaces":[
			{"network":{"id":112}},{"network":{"id":113}},{"network":{"id":114}},{"network":null}]}}`))
	})
	f.route("GET", "/api/networks/112", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"network":{"id":112,"labels":["web","pcx-group:edge","pcx-group:core"]}}`))
	})
	f.route("GET", "/api/networks/113", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"network":{"id":113,"labels":["pcx-group:core","pcx-group:"]}}`))
	})
	var refuse atomic.Bool
	f.route("GET", "/api/networks/114", func(w http.ResponseWriter, _ *http.Request) {
		if refuse.Load() {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"success":false,"msg":"forbidden"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	c := f.client(t)
	got, err := c.RouterPeeringGroups(t.Context(), 99)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"core", "edge"}; !reflect.DeepEqual(got, want) {
		t.Errorf("groups = %q, want %q", got, want)
	}
	refuse.Store(true)
	if _, err := c.RouterPeeringGroups(t.Context(), 99); err == nil {
		t.Error("a refused network read was not returned as an error")
	}
}
