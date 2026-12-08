package client

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
)

// peeringLabel starts the label MTN's peering workflow keeps on every network of a group's routers
// ("pcx-group:<group>"). The workflow rewrites the labels from the cloud on every run, and they are
// the only part of a group a tenant can read: the group's own network is hidden from tenants
// (MTN-Cloud-Service-Automation, VPC Peering DESIGN.md, sections 8 and 9).
const peeringLabel = "pcx-group:"

// PeeringGroup is a network peering group as a tenant sees it: its networks (the ones with its
// label) and its routers (the ones with such a network on them), each sorted by name, then ID.
type PeeringGroup struct {
	Name     string
	Routers  []PeeringRouter
	Networks []PeeringNetwork
}

// PeeringRouter is a router in a peering group.
type PeeringRouter struct {
	ID   int64
	Name string
}

// PeeringNetwork is a network in a peering group.
type PeeringNetwork struct {
	ID   int64
	Name string
	CIDR string
}

// RouterIDs returns the IDs of the group's routers, sorted.
func (g *PeeringGroup) RouterIDs() []int64 {
	out := make([]int64, len(g.Routers))
	for i, r := range g.Routers {
		out[i] = r.ID
	}
	slices.Sort(out)
	return out
}

// HasRouter reports whether the group has a router with this ID or name.
func (g *PeeringGroup) HasRouter(idOrName string) bool {
	return slices.ContainsFunc(g.Routers, func(r PeeringRouter) bool { return matches(r.ID, r.Name, idOrName) })
}

// HasNetwork reports whether the group has a network with this ID or name.
func (g *PeeringGroup) HasNetwork(idOrName string) bool {
	return slices.ContainsFunc(g.Networks, func(n PeeringNetwork) bool { return matches(n.ID, n.Name, idOrName) })
}

func matches(id int64, name, idOrName string) bool {
	return strconv.FormatInt(id, 10) == idOrName || name == idOrName
}

// PeeringGroups returns every network peering group the caller can see, by name. A group whose
// networks are on no router the caller can see is listed with no routers.
func (c *Client) PeeringGroups(ctx context.Context) (map[string]*PeeringGroup, error) {
	groups, _, err := c.PeeringGroupsAndRouters(ctx)
	return groups, err
}

// PeeringGroupsAndRouters is PeeringGroups plus the router list it reads, so a caller that also
// needs every router (to find one by name) makes no second call.
func (c *Client) PeeringGroupsAndRouters(ctx context.Context) (map[string]*PeeringGroup, []*Router, error) {
	nets, err := c.ListNetworks(ctx)
	if err != nil {
		return nil, nil, err
	}
	routers, err := c.ListRouters(ctx)
	if err != nil {
		return nil, nil, err
	}
	groupsOf := map[int64][]string{} // network ID -> its groups
	out := map[string]*PeeringGroup{}
	for _, n := range nets {
		for _, l := range n.Labels {
			if name, ok := strings.CutPrefix(l, peeringLabel); ok && name != "" && !slices.Contains(groupsOf[n.ID], name) {
				groupsOf[n.ID] = append(groupsOf[n.ID], name)
				if out[name] == nil {
					out[name] = &PeeringGroup{Name: name}
				}
				out[name].Networks = append(out[name].Networks, PeeringNetwork{ID: n.ID, Name: n.Name, CIDR: n.CIDR})
			}
		}
	}
	for _, r := range routers {
		for _, id := range r.NetworkIDs {
			for _, name := range groupsOf[id] {
				if g := out[name]; !g.HasRouter(strconv.FormatInt(r.ID, 10)) {
					g.Routers = append(g.Routers, PeeringRouter{ID: r.ID, Name: r.Name})
				}
			}
		}
	}
	for _, g := range out {
		slices.SortFunc(g.Routers, func(a, b PeeringRouter) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) })
		slices.SortFunc(g.Networks, func(a, b PeeringNetwork) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) })
	}
	return out, routers, nil
}

// OrderPeering places one network peering order (catalog item name, form values in config) and
// waits for its run to end. The workflow doesn't guard against two runs at once, and a run
// recalculates every group that shares a router with the one it changes, so this provider places
// one peering order at a time. It returns the ordered item whenever the order was placed, also
// with an error.
func (c *Client) OrderPeering(ctx context.Context, itemName string, config map[string]any) (*OrderedItem, error) {
	unlock, err := c.keyLock(ctx, "network-peering", "network peering")
	if err != nil {
		return nil, err
	}
	defer unlock()
	item, err := c.OrderWorkflow(ctx, itemName, config)
	if err != nil {
		return nil, err
	}
	got, err := c.WaitForExecution(ctx, item.ID)
	if got != nil {
		item = got
	}
	return item, err
}

// RouterPeeringGroups returns the peering groups a router is in, sorted, from the labels on the
// networks it has now: one read of the router and one per network, not a list of everything.
func (c *Client) RouterPeeringGroups(ctx context.Context, routerID int64) ([]string, error) {
	rt, err := c.GetRouter(ctx, routerID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, id := range rt.NetworkIDs {
		n, err := c.GetNetwork(ctx, id)
		if IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, l := range n.Labels {
			if g, ok := strings.CutPrefix(l, peeringLabel); ok && g != "" && !slices.Contains(out, g) {
				out = append(out, g)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}
