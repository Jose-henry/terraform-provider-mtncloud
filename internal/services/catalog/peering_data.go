package catalog

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/datasourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/mtn/terraform-provider-mtncloud/internal/client"
)

// DataSources lists every data source in this package, for the provider to register.
func DataSources() []func() datasource.DataSource {
	return []func() datasource.DataSource{newNetworkPeeringData, newNetworkPeeringsData}
}

// Both peering data sources read groups made anywhere, Terraform or the console, from the same
// labels as the resource (D-049). A group can be found by a router or network in it, by ID or name:
// a group's name is only a label, and the routers and networks are what people know.

var (
	peeringRouterType  = types.ObjectType{AttrTypes: map[string]attr.Type{"id": types.StringType, "name": types.StringType}}
	peeringNetworkType = types.ObjectType{AttrTypes: map[string]attr.Type{"id": types.StringType, "name": types.StringType, "cidr": types.StringType}}
	peeringGroupType   = types.ObjectType{AttrTypes: map[string]attr.Type{
		"name": types.StringType, "routers": types.ListType{ElemType: peeringRouterType}, "networks": types.ListType{ElemType: peeringNetworkType},
	}}
)

func peeringMembers() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"routers": schema.ListNestedAttribute{Computed: true, Description: "The group's routers that you can see, sorted by name.",
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"id":   schema.StringAttribute{Computed: true, Description: "The router's ID, as `mtncloud_network_peering` takes it."},
				"name": schema.StringAttribute{Computed: true, Description: "The router's name."},
			}}},
		"networks": schema.ListNestedAttribute{Computed: true, Description: "The networks the group connects, sorted by name.",
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"id":   schema.StringAttribute{Computed: true, Description: "The network's ID."},
				"name": schema.StringAttribute{Computed: true, Description: "The network's name."},
				"cidr": schema.StringAttribute{Computed: true, Description: "The network's address range."},
			}}},
	}
}

// members returns the group's routers and networks as attribute values.
func members(g *client.PeeringGroup) (routers, networks types.List) {
	rs := make([]attr.Value, len(g.Routers))
	for i, r := range g.Routers {
		rs[i] = types.ObjectValueMust(peeringRouterType.AttrTypes, map[string]attr.Value{
			"id": types.StringValue(strconv.FormatInt(r.ID, 10)), "name": types.StringValue(r.Name)})
	}
	ns := make([]attr.Value, len(g.Networks))
	for i, n := range g.Networks {
		ns[i] = types.ObjectValueMust(peeringNetworkType.AttrTypes, map[string]attr.Value{
			"id": types.StringValue(strconv.FormatInt(n.ID, 10)), "name": types.StringValue(n.Name), "cidr": types.StringValue(n.CIDR)})
	}
	return types.ListValueMust(peeringRouterType, rs), types.ListValueMust(peeringNetworkType, ns)
}

// pick returns the groups that match the filters, sorted by name. Empty filters match every group.
func pick(groups map[string]*client.PeeringGroup, name, router, network string) []*client.PeeringGroup {
	var out []*client.PeeringGroup
	for _, g := range groups {
		if (name == "" || g.Name == name) && (router == "" || g.HasRouter(router)) && (network == "" || g.HasNetwork(network)) {
			out = append(out, g)
		}
	}
	slices.SortFunc(out, func(a, b *client.PeeringGroup) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func groupNames(gs []*client.PeeringGroup) string {
	if len(gs) == 0 {
		return "none"
	}
	names := make([]string, len(gs))
	for i, g := range gs {
		names[i] = g.Name
	}
	return strings.Join(names, ", ")
}

// peeringDataBase gives both data sources their client.
type peeringDataBase struct{ client *client.Client }

func (d *peeringDataBase) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	c, ok := req.ProviderData.(*client.Client)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("expected *client.Client, got %T. This is a provider bug.", req.ProviderData))
		return
	}
	d.client = c
}

// groups reads every group, or adds an error.
func (d *peeringDataBase) groups(ctx context.Context, resp *datasource.ReadResponse) map[string]*client.PeeringGroup {
	if d.client == nil {
		resp.Diagnostics.AddError("MTN Cloud provider is not configured yet",
			"The provider block uses values that are only known after apply. Use values known at plan time, or apply the resources they come from first.")
		return nil
	}
	groups, err := d.client.PeeringGroups(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Unable to read your peering groups", err.Error())
		return nil
	}
	return groups
}

// --- mtncloud_network_peering: one group ---------------------------------------------------

type peeringData struct{ peeringDataBase }

func newNetworkPeeringData() datasource.DataSource { return &peeringData{} }

var _ datasource.DataSourceWithConfigValidators = (*peeringData)(nil)

type peeringDataModel struct {
	ID       types.String `tfsdk:"id"`
	Name     types.String `tfsdk:"name"`
	Router   types.String `tfsdk:"router"`
	Network  types.String `tfsdk:"network"`
	Routers  types.List   `tfsdk:"routers"`
	Networks types.List   `tfsdk:"networks"`
}

func (d *peeringData) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_network_peering"
}

func (d *peeringData) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attrs := map[string]schema.Attribute{
		"id": schema.StringAttribute{Computed: true, Description: "The group's name."},
		// Optional+Computed: a lookup key, or read back when the group is found by router or network.
		"name": schema.StringAttribute{Optional: true, Computed: true,
			Description: "The group's name. Set exactly one of `name`, `router` and `network`."},
		"router": schema.StringAttribute{Optional: true,
			Description: "Find the group by a router in it: its ID or its name."},
		"network": schema.StringAttribute{Optional: true,
			Description: "Find the group by a network it connects: its ID or its name."},
	}
	for k, v := range peeringMembers() {
		attrs[k] = v
	}
	resp.Schema = schema.Schema{
		Description: "One of your network peering groups, made with Terraform or from the **MTN Network Peering** catalog item, " +
			"found by its name or by a router or network in it. A router can be in more than one group (a hub, for " +
			"example): when the router or network matches several groups, the error names them; use `name`, or " +
			"`mtncloud_network_peerings`.",
		Attributes: attrs,
	}
}

func (d *peeringData) ConfigValidators(context.Context) []datasource.ConfigValidator {
	return []datasource.ConfigValidator{datasourcevalidator.ExactlyOneOf(path.MatchRoot("name"), path.MatchRoot("router"), path.MatchRoot("network"))}
}

func (d *peeringData) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m peeringDataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	groups := d.groups(ctx, resp)
	if resp.Diagnostics.HasError() {
		return
	}
	what := "named " + strconv.Quote(m.Name.ValueString())
	switch {
	case m.Router.ValueString() != "":
		what = "with router " + strconv.Quote(m.Router.ValueString())
	case m.Network.ValueString() != "":
		what = "with network " + strconv.Quote(m.Network.ValueString())
	}
	found := pick(groups, m.Name.ValueString(), m.Router.ValueString(), m.Network.ValueString())
	switch len(found) {
	case 0:
		resp.Diagnostics.AddError("No such peering group",
			fmt.Sprintf("You have no peering group %s. Your groups: %s.", what, groupNames(pick(groups, "", "", ""))))
		return
	case 1:
	default:
		resp.Diagnostics.AddError("More than one peering group",
			fmt.Sprintf("These peering groups are %s: %s. Choose one with name, or list them with mtncloud_network_peerings.", what, groupNames(found)))
		return
	}
	g := found[0]
	m.ID, m.Name = types.StringValue(g.Name), types.StringValue(g.Name)
	m.Routers, m.Networks = members(g)
	resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
}

// --- mtncloud_network_peerings: every group ------------------------------------------------

type peeringsData struct{ peeringDataBase }

func newNetworkPeeringsData() datasource.DataSource { return &peeringsData{} }

var _ datasource.DataSourceWithConfigValidators = (*peeringsData)(nil)

type peeringsDataModel struct {
	ID      types.String `tfsdk:"id"`
	Router  types.String `tfsdk:"router"`
	Network types.String `tfsdk:"network"`
	Names   types.List   `tfsdk:"names"`
	Groups  types.List   `tfsdk:"groups"`
}

func (d *peeringsData) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_network_peerings"
}

func (d *peeringsData) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	group := map[string]schema.Attribute{"name": schema.StringAttribute{Computed: true, Description: "The group's name."}}
	for k, v := range peeringMembers() {
		group[k] = v
	}
	resp.Schema = schema.Schema{
		Description: "Your network peering groups, made with Terraform or from the **MTN Network Peering** catalog item, " +
			"optionally only those with a given router or network.",
		Attributes: map[string]schema.Attribute{
			"id":      schema.StringAttribute{Computed: true, Description: "Always `network-peerings`."},
			"router":  schema.StringAttribute{Optional: true, Description: "Only the groups with this router in them: its ID or its name."},
			"network": schema.StringAttribute{Optional: true, Description: "Only the groups that connect this network: its ID or its name."},
			"names":   schema.ListAttribute{Computed: true, ElementType: types.StringType, Description: "The groups' names, sorted."},
			"groups": schema.ListNestedAttribute{Computed: true, Description: "The groups, sorted by name.",
				NestedObject: schema.NestedAttributeObject{Attributes: group}},
		},
	}
}

func (d *peeringsData) ConfigValidators(context.Context) []datasource.ConfigValidator {
	return []datasource.ConfigValidator{datasourcevalidator.Conflicting(path.MatchRoot("router"), path.MatchRoot("network"))}
}

func (d *peeringsData) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m peeringsDataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	groups := d.groups(ctx, resp)
	if resp.Diagnostics.HasError() {
		return
	}
	found := pick(groups, "", m.Router.ValueString(), m.Network.ValueString())
	names := make([]attr.Value, len(found))
	values := make([]attr.Value, len(found))
	for i, g := range found {
		routers, networks := members(g)
		names[i] = types.StringValue(g.Name)
		values[i] = types.ObjectValueMust(peeringGroupType.AttrTypes, map[string]attr.Value{
			"name": types.StringValue(g.Name), "routers": routers, "networks": networks})
	}
	m.ID = types.StringValue("network-peerings")
	m.Names = types.ListValueMust(types.StringType, names)
	m.Groups = types.ListValueMust(peeringGroupType, values)
	resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
}
