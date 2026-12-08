package catalog

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/mtn/terraform-provider-mtncloud/internal/client"
)

// Network peering is run by MTN's "MTN Network Peering" catalog item (code pcx-peer): one order per
// action (create, add, remove, delete), each a workflow run that checks every rule before changing
// anything (D-049). Source: MTN-Cloud-Service-Automation, VPC Peering (Operational).
var peeringItem = client.CatalogRef("pcx-peer")

const (
	peeringTimeout = 30 * time.Minute
	// A group holds at most 29 routers (its /27 peering network), and one order takes at most 20.
	peeringMaxRouters = 29
	peeringOrderMax   = 20
	fullMesh          = "full_mesh"
	hubAndSpoke       = "hub_and_spoke"
)

// peeringDesigns maps the attribute's values to the form's.
var peeringDesigns = map[string]string{fullMesh: "mesh", hubAndSpoke: "hub"}

// peeringName is the workflow's own rule for a group name.
var peeringName = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,18}[a-z0-9])?$`)

// routerRef is a router's ID as MTN Cloud writes it (no leading zeros, so it reads back the same),
// or a name that isn't only digits.
var routerRef = regexp.MustCompile(`^([1-9][0-9]*|.*[^0-9].*)$`)

var digits = regexp.MustCompile(`^[0-9]+$`)

// errNoRouterNamed: no router has this name yet. At plan time it may be one the same apply creates.
var errNoRouterNamed = errors.New("you have no router named")

// routerIndex finds the routers a configuration names by ID or by name.
type routerIndex []*client.Router

// is reports whether ref (an ID, or a name that isn't only digits) means this router.
func is(id int64, name, ref string) bool {
	return strconv.FormatInt(id, 10) == ref || (!digits.MatchString(ref) && name == ref)
}

// resolve returns the ID of the one router ref means.
func (x routerIndex) resolve(ref string) (int64, error) {
	var hits []string
	var id int64
	for _, r := range x {
		if is(r.ID, r.Name, ref) {
			id = r.ID
			hits = append(hits, strconv.FormatInt(r.ID, 10))
		}
	}
	switch {
	case len(hits) == 1:
		return id, nil
	case len(hits) > 1:
		return 0, fmt.Errorf("%d routers are named %q (IDs %s): use the ID", len(hits), ref, strings.Join(hits, ", "))
	case digits.MatchString(ref):
		return 0, fmt.Errorf("you have no router with ID %s", ref)
	}
	return 0, fmt.Errorf("%w %q", errNoRouterNamed, ref)
}

// resolveAll returns the IDs of the routers refs mean, sorted. Two refs for one router are an error.
func (x routerIndex) resolveAll(refs []string) ([]int64, error) {
	seen := map[int64]string{}
	out := make([]int64, 0, len(refs))
	var errs []string
	for _, ref := range refs {
		id, err := x.resolve(ref)
		switch {
		case err != nil:
			errs = append(errs, err.Error())
		case seen[id] != "":
			errs = append(errs, fmt.Sprintf("%q and %q are the same router (ID %d): list it once", seen[id], ref, id))
		default:
			seen[id] = ref
			out = append(out, id)
		}
	}
	if len(errs) > 0 {
		return nil, errors.New(strings.Join(errs, "; "))
	}
	slices.Sort(out)
	return out, nil
}

// read returns every peering group and every router, from one network list and one router list.
func (r *peeringResource) read(ctx context.Context, diags *diag.Diagnostics) (map[string]*client.PeeringGroup, routerIndex) {
	groups, routers, err := r.client.PeeringGroupsAndRouters(ctx)
	if err != nil {
		diags.AddError("Unable to read your peering groups", err.Error())
		return nil, nil
	}
	return groups, routers
}

// knownStrings returns the known values of a set, and whether every value is known. A router made
// in the same apply gives an unknown ID inside an otherwise known set.
func knownStrings(s types.Set) (vals []string, all bool) {
	if s.IsNull() || s.IsUnknown() {
		return nil, false
	}
	all = true
	for _, e := range s.Elements() {
		v, ok := e.(types.String)
		if !ok || v.IsUnknown() || v.IsNull() {
			all = false
			continue
		}
		vals = append(vals, v.ValueString())
	}
	return vals, all
}

// spelled returns the group's routers as the configuration wrote them: a router keeps the ref in refs
// that still means it and only it; the others (added outside Terraform, or whose name another router
// now shares) are written as their IDs.
func spelled(refs []string, g *client.PeeringGroup, idx routerIndex) types.Set {
	out := make([]string, 0, len(g.Routers))
	for _, rt := range g.Routers {
		ref := strconv.FormatInt(rt.ID, 10)
		for _, s := range refs {
			if id, err := idx.resolve(s); err == nil && id == rt.ID {
				ref = s
				break
			}
		}
		out = append(out, ref)
	}
	s, _ := types.SetValueFrom(context.Background(), types.StringType, out)
	return s
}

// hubOf returns the router the hub ref means among the group's routers (written as refs in state),
// and whether one does. A hub that still means one of them hasn't left, whatever else now shares its
// name. When state still writes the hub as a name two routers share (no refresh since), it is in the
// group but which router it is can't be told: the ID returned is 0.
func hubOf(hub string, refs []string, idx routerIndex) (int64, bool) {
	in := slices.Contains(refs, hub)
	for _, rt := range idx {
		if !is(rt.ID, rt.Name, hub) {
			continue
		}
		for _, s := range refs {
			if id, err := idx.resolve(s); err == nil && id == rt.ID {
				return rt.ID, true
			}
			in = in || is(rt.ID, rt.Name, s)
		}
	}
	return 0, in
}

type peeringResource struct{ base }

func newNetworkPeering() resource.Resource { return &peeringResource{} }

var (
	_ resource.ResourceWithValidateConfig = (*peeringResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*peeringResource)(nil)
	_ resource.ResourceWithImportState    = (*peeringResource)(nil)
)

type peeringModel struct {
	ID       types.String   `tfsdk:"id"`
	Name     types.String   `tfsdk:"name"`
	Design   types.String   `tfsdk:"design"`
	Routers  types.Set      `tfsdk:"routers"`
	Hub      types.String   `tfsdk:"hub"`
	Timeouts timeouts.Value `tfsdk:"timeouts"`
}

func (r *peeringResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_network_peering"
}

// replaceUnlessImported replaces the group when design or hub changes, except on the first apply
// after an import: tenants can't read either, so an import adopts them from the configuration.
func replaceUnlessImported() planmodifier.String {
	return stringplanmodifier.RequiresReplaceIf(func(ctx context.Context, req planmodifier.StringRequest, resp *stringplanmodifier.RequiresReplaceIfFuncResponse) {
		var design types.String
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("design"), &design)...)
		resp.RequiresReplace = !design.IsNull()
	}, "Changing it recreates the group.", "Changing it recreates the group.")
}

func (r *peeringResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A network peering group: MTN Routers, in one project or several, whose networks reach each other " +
			"through a private peering network, in a full mesh or through one hub router. Every change is an order of " +
			"the **MTN Network Peering** catalog item, which checks all of its rules before changing anything.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed: true, Description: "The group's name: MTN Cloud knows a peering group by its name.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required: true,
				Description: "The group's name: 1 to 20 lowercase letters, digits and hyphens, starting with a letter and not " +
					"ending with a hyphen. Changing it recreates the group.",
				Validators: []validator.String{stringvalidator.RegexMatches(peeringName,
					"must be 1 to 20 lowercase letters, digits and hyphens, start with a letter and not end with a hyphen")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			// Optional+Computed: the user picks it, or it defaults to full mesh.
			"design": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString(fullMesh),
				Description: "`full_mesh` (every router reaches the others directly; best for 2 to 4 routers) or `hub_and_spoke` " +
					"(all traffic goes through `hub`; best for 5 or more). Defaults to `full_mesh`. Changing it recreates the group.",
				Validators:    []validator.String{stringvalidator.OneOf(fullMesh, hubAndSpoke)},
				PlanModifiers: []planmodifier.String{replaceUnlessImported()},
			},
			"routers": schema.SetAttribute{
				Required: true, ElementType: types.StringType,
				Description: "The routers in the group, 2 to 29, each by ID (`mtncloud_router.app.id`) or by name; a value of " +
					"only digits is an ID. A name must match exactly one router. Kept as you write it. A router brings every " +
					"network on it. Routers are added and removed in place: added first, then removed, so the routers that stay " +
					"never lose their routes. Removing routers until fewer than 2 are left isn't possible: destroy the group instead.",
				Validators: []validator.Set{
					setvalidator.SizeBetween(2, peeringMaxRouters),
					setvalidator.ValueStringsAre(stringvalidator.RegexMatches(routerRef, "must be a router ID or name")),
				},
			},
			"hub": schema.StringAttribute{
				Optional: true,
				Description: "With `hub_and_spoke`: the hub router, by ID or by name, one of `routers` (written either way). " +
					"The hub is chosen when the group is created and can't leave it. Changing it to another router recreates the " +
					"group; writing the same router another way (its ID for its name) doesn't.",
				// No replace modifier: ModifyPlan decides, as it can tell the same router written another
				// way from a new hub (a plan modifier has no client).
				Validators: []validator.String{stringvalidator.RegexMatches(routerRef, "must be a router ID or name")},
			},
		},
		Blocks: map[string]schema.Block{"timeouts": timeouts.Block(ctx, timeouts.Opts{Create: true, Update: true, Delete: true})},
	}
}

// ValidateConfig checks the hub against the design and the routers.
func (r *peeringResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m peeringModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || m.Design.IsUnknown() || m.Hub.IsUnknown() {
		return
	}
	hub := m.Design.ValueString() == hubAndSpoke
	switch {
	case hub && m.Hub.IsNull():
		resp.Diagnostics.AddAttributeError(path.Root("hub"), "Hub router missing",
			"A hub_and_spoke group needs a hub: set hub to one of its routers, by ID or name.")
	case !hub && !m.Hub.IsNull():
		resp.Diagnostics.AddAttributeError(path.Root("hub"), "Hub needs hub_and_spoke",
			`A full mesh has no hub: remove hub, or set design = "hub_and_spoke".`)
	}
}

// ModifyPlan resolves the routers and the hub the plan names, so a wrong name, a name shared by
// two routers, a router listed twice or a hub outside the group fails at plan time. It also plans
// a hub-and-spoke group whose hub has left it outside Terraform as deleted and created again:
// MTN's workflow (PcxPeering.sh, "its hub router has left it") refuses any other order for it.
func (r *peeringResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var plan, state peeringModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	exists := !req.State.Raw.IsNull()
	// A new hub recreates the group, except the first apply after an import (state design null),
	// which only records it, and the same router written another way (an ID for a name, or a name
	// for an ID). The framework only adds replace paths here, so the hub has no replace modifier.
	hubMoved := exists && !state.Design.IsNull() && !plan.Hub.Equal(state.Hub)
	replaceHub := func() { resp.RequiresReplace = append(resp.RequiresReplace, path.Root("hub")) }
	if r.client == nil {
		if hubMoved {
			replaceHub()
		}
		return
	}
	stateRefs, _ := knownStrings(state.Routers)
	hubbed := exists && state.Design.ValueString() == hubAndSpoke && !state.Hub.IsNull()
	// Nothing changed and the hub is written as one of the routers: no lookup needed.
	if exists && plan.Routers.Equal(state.Routers) && plan.Hub.Equal(state.Hub) &&
		(!hubbed || slices.Contains(stateRefs, state.Hub.ValueString())) {
		return
	}
	// Routers made in this apply have unknown IDs (and only the known values can be checked);
	// a name not found yet may be one of them (mtncloud_router.x.name is known at plan time).
	// Both are resolved again at apply, before any order.
	planRefs, allKnown := knownStrings(plan.Routers)
	if hubMoved && (plan.Hub.IsUnknown() || plan.Hub.IsNull() || state.Hub.IsNull()) {
		replaceHub()
		hubMoved = false
	}
	if len(planRefs) == 0 && !hubbed && !hubMoved {
		return
	}
	var idx routerIndex
	if list, err := r.client.ListRouters(ctx); err != nil {
		resp.Diagnostics.AddError("Unable to read your routers", err.Error())
	} else {
		idx = list
	}
	if idx == nil {
		if hubMoved {
			replaceHub()
		}
		return
	}
	if hubMoved {
		old, in := hubOf(state.Hub.ValueString(), stateRefs, idx)
		if hub, err := idx.resolve(plan.Hub.ValueString()); !in || old == 0 || err != nil || hub != old {
			replaceHub()
		}
	}
	var refs []string
	for _, ref := range planRefs {
		if _, err := idx.resolve(ref); !errors.Is(err, errNoRouterNamed) {
			refs = append(refs, ref)
		}
	}
	want, err := idx.resolveAll(refs)
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("routers"), "Unknown router", err.Error())
	}
	if plan.Design.ValueString() == hubAndSpoke && !plan.Hub.IsNull() && !plan.Hub.IsUnknown() {
		hub, err := idx.resolve(plan.Hub.ValueString())
		switch {
		case errors.Is(err, errNoRouterNamed) && exists && !plan.Hub.Equal(state.Hub):
			// For a group that exists, a new hub means replacing it, and the replacement would delete
			// the group before finding out the name is wrong.
			resp.Diagnostics.AddAttributeError(path.Root("hub"), "Unknown router", err.Error()+
				". For a router this apply creates, use its ID (mtncloud_router.<name>.id).")
		case errors.Is(err, errNoRouterNamed):
		case err != nil:
			resp.Diagnostics.AddAttributeError(path.Root("hub"), "Unknown router", err.Error())
		case want != nil && allKnown && len(refs) == len(planRefs) && !slices.Contains(want, hub):
			resp.Diagnostics.AddAttributeError(path.Root("hub"), "Hub not in the group",
				fmt.Sprintf("The hub (router %s) must be one of routers.", plan.Hub.ValueString()))
		}
	}
	if !hubbed {
		return
	}
	// MTN's workflow refuses to add or remove routers in a group whose hub has left; it only deletes
	// it. So the group is created again: routers always differ then (the configuration lists the
	// hub, the group no longer has it), and Terraform replaces only on a path that changes.
	_, in := hubOf(state.Hub.ValueString(), stateRefs, idx)
	if in || plan.Routers.Equal(state.Routers) {
		return
	}
	hubRef, g := state.Hub.ValueString(), state.ID.ValueString()
	hubExists := slices.ContainsFunc(idx, func(rt *client.Router) bool { return is(rt.ID, rt.Name, hubRef) })
	_, planErr := idx.resolve(plan.Hub.ValueString())
	switch {
	case hubExists:
		// The labels only show routers with a network of this login's: a hub whose networks were
		// unplugged (a failed router delete does that) is still the group's hub in the cloud. So no
		// replace here, and a warning rather than an error: an error would also stop the
		// terraform apply -replace this advises (Terraform plans with the provider first).
		resp.Diagnostics.AddAttributeWarning(path.Root("hub"), "Peering group's hub not seen",
			fmt.Sprintf("Hub router %s shows in no network of group %q that you can see: its networks may have been unplugged, "+
				"or it may have left the group. Order List from the MTN Network Peering catalog item to refresh the group, then "+
				"plan again. If List says the hub router is missing, run terraform apply -replace on this resource to delete "+
				"the group and create it again.", hubRef, g))
	case planErr != nil:
		resp.Diagnostics.AddAttributeError(path.Root("hub"), "Peering group lost its hub",
			fmt.Sprintf("Hub router %s has left group %q and no longer exists. Set hub to another router in routers: the "+
				"group will then be deleted and created again.", hubRef, g))
	default:
		// MTN's workflow only deletes a group whose hub has left, so it is created again: routers
		// always differ then, and Terraform replaces only on a path that changes.
		resp.RequiresReplace = append(resp.RequiresReplace, path.Root("routers"))
		resp.Diagnostics.AddAttributeWarning(path.Root("hub"), "Peering group lost its hub",
			fmt.Sprintf("Hub router %s has left group %q outside Terraform; the group will be deleted and created again. "+
				"Its routers lose their peering routes until it is.", hubRef, g))
	}
}

// hubLeftRefusal reports whether MTN's workflow refused an order because the group's hub has left
// it. Both wordings start the same: before 2026-12-08 every order was refused ("delete the group
// and create it again"); since then only add, remove and merge ("order Delete for this group").
func hubLeftRefusal(why string) bool {
	return strings.Contains(why, "is hub and spoke but its hub router has left it")
}

func setStrings(ctx context.Context, s types.Set, diags *diag.Diagnostics) []string {
	var out []string
	diags.Append(s.ElementsAs(ctx, &out, false)...)
	return out
}

// batches splits routers into orders of at most peeringOrderMax.
func batches(routers []int64) [][]int64 {
	var out [][]int64
	for len(routers) > peeringOrderMax {
		out = append(out, routers[:peeringOrderMax])
		routers = routers[peeringOrderMax:]
	}
	if len(routers) > 0 {
		out = append(out, routers)
	}
	return out
}

// order places one peering order and waits for it. A failed run is an error with the workflow's
// own last lines, which say whether anything was changed: unchanged reports a run that failed
// saying "No changes were made.".
func (r *peeringResource) order(ctx context.Context, cfg map[string]any, what string, diags *diag.Diagnostics) (ok, unchanged bool) {
	name, err := r.itemName(ctx, peeringItem)
	if err != nil {
		diags.AddError("Unable to "+what, err.Error())
		return false, false
	}
	item, err := r.client.OrderPeering(ctx, name, cfg)
	if item == nil {
		diags.AddError("Unable to "+what, err.Error())
		return false, false
	}
	if done, ok := client.ExecutionDone(item.Execution); (done && !ok) || strings.EqualFold(item.Status, "failed") {
		why := message(item)
		if item.Execution != nil {
			if f := r.client.ExecutionFailure(ctx, item.Execution.ID, nil); f != "" {
				why = ":\n" + f + "\n"
			}
		}
		if hubLeftRefusal(why) {
			diags.AddError("Peering group lost its hub", fmt.Sprintf("Order %d was refused: the group's hub router has left it "+
				"outside Terraform%s MTN Cloud now only deletes such a group. Run terraform apply -replace on this resource to "+
				"delete the group and create it again.", item.ID, why))
			return false, strings.Contains(why, "No changes were made.")
		}
		diags.AddError("Unable to "+what, fmt.Sprintf("Order %d ended with %q%s", item.ID, executionStatus(item), why))
		return false, strings.Contains(why, "No changes were made.")
	}
	if err != nil {
		diags.AddError("Unable to "+what, fmt.Sprintf("Order %d was placed, but its result isn't known: %s. "+
			"Check it under Catalog > Inventory; the next plan reads the group again.", item.ID, err))
		return false, false
	}
	return true, false
}

func (r *peeringResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if !r.ready(&resp.Diagnostics) {
		return
	}
	var m peeringModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	timeout, d := m.Timeouts.Create(ctx, peeringTimeout)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	name := m.Name.ValueString()
	groups, idx := r.read(ctx, &resp.Diagnostics)
	if idx == nil {
		return
	}
	if _, ok := groups[name]; ok { // never ordered twice (a retry after a lost reply finds it here)
		resp.Diagnostics.AddAttributeError(path.Root("name"), "Peering group already exists",
			fmt.Sprintf("You already have a peering group %q. Import it (terraform import <address> %s), or choose another name. "+
				"If the group was deleted, its labels may be out of date: order List from the MTN Network Peering catalog item to "+
				"refresh them.", name, name))
		return
	}
	refs := setStrings(ctx, m.Routers, &resp.Diagnostics)
	routers, err := idx.resolveAll(refs)
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("routers"), "Unknown router", err.Error())
		return
	}
	cfg := map[string]any{"pcxAction": "create", "pcxNewGroup": name, "pcxDesign": peeringDesigns[m.Design.ValueString()]}
	// The first order creates the group with up to 20 routers, the hub among them; the rest are added.
	if m.Design.ValueString() == hubAndSpoke {
		hub, err := idx.resolve(m.Hub.ValueString())
		if err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("hub"), "Unknown router", err.Error())
			return
		}
		if !slices.Contains(routers, hub) {
			resp.Diagnostics.AddAttributeError(path.Root("hub"), "Hub not in the group",
				fmt.Sprintf("The hub (router %s) must be one of routers.", m.Hub.ValueString()))
			return
		}
		routers = append([]int64{hub}, slices.DeleteFunc(routers, func(id int64) bool { return id == hub })...)
		cfg["pcxHub"] = strconv.FormatInt(hub, 10)
	}
	parts := batches(routers)
	cfg["pcxRouters"] = parts[0]
	m.ID = types.StringValue(name)
	created, unchanged := r.order(ctx, cfg, "create the peering group", &resp.Diagnostics)
	ok := created
	for _, part := range parts[1:] {
		if ok {
			ok, _ = r.order(ctx, map[string]any{"pcxAction": "add", "pcxGroup": name, "pcxRouters": part}, "add routers to the peering group", &resp.Diagnostics)
		}
	}
	if ok {
		resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
		return
	}
	// Kept in state when this resource made the group (a later add failed, or the create failed
	// part way), so the next apply replaces it rather than leaving it behind. A create refused
	// before any change never adopts a group of that name made elsewhere in the meantime.
	if !created && unchanged {
		return
	}
	if groups, idx, err = r.client.PeeringGroupsAndRouters(ctx); err == nil {
		if got, exists := groups[name]; exists {
			if len(got.Routers) > 0 {
				m.Routers = spelled(refs, got, idx)
			}
			resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
		}
	}
}

func (r *peeringResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if !r.ready(&resp.Diagnostics) {
		return
	}
	var m peeringModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	groups, idx := r.read(ctx, &resp.Diagnostics)
	if idx == nil {
		return
	}
	got, ok := groups[m.ID.ValueString()]
	if !ok {
		resp.State.RemoveResource(ctx)
		return
	}
	m.Name = m.ID
	// With none of its routers visible to this login, the group's routers can't be read: kept.
	// Otherwise each router keeps the ID or name state wrote it with, while that still means it.
	if len(got.Routers) > 0 {
		m.Routers = spelled(setStrings(ctx, m.Routers, &resp.Diagnostics), got, idx)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
}

func (r *peeringResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if !r.ready(&resp.Diagnostics) {
		return
	}
	var plan, state peeringModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	timeout, d := plan.Timeouts.Update(ctx, peeringTimeout)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	name := state.ID.ValueString()
	groups, idx := r.read(ctx, &resp.Diagnostics)
	if idx == nil {
		return
	}
	got, ok := groups[name]
	if !ok {
		resp.Diagnostics.AddError("Peering group not found",
			fmt.Sprintf("Peering group %q is gone. Run terraform plan again: it will create the group.", name))
		return
	}
	wantRefs, haveRefs := setStrings(ctx, plan.Routers, &resp.Diagnostics), setStrings(ctx, state.Routers, &resp.Diagnostics)
	want, err := idx.resolveAll(wantRefs)
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("routers"), "Unknown router", err.Error())
		return
	}
	// The routers the group has now, read from MTN Cloud rather than from the names in state: a
	// name another router took since would no longer say which router it was.
	// With none of them visible to this login, state's are used.
	have := got.RouterIDs()
	if len(have) == 0 {
		if have, err = idx.resolveAll(haveRefs); err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("routers"), "Unknown router", err.Error())
			return
		}
	}
	slices.Sort(have)
	// ref writes each router as the configuration does, else as state did, else as its ID.
	ref := map[int64]string{}
	for _, id := range have {
		ref[id] = strconv.FormatInt(id, 10)
	}
	for _, s := range append(slices.Clone(haveRefs), wantRefs...) {
		if id, e := idx.resolve(s); e == nil {
			if _, known := ref[id]; known || slices.Contains(want, id) {
				ref[id] = s
			}
		}
	}
	added := slices.DeleteFunc(slices.Clone(want), func(id int64) bool { return slices.Contains(have, id) })
	removed := slices.DeleteFunc(slices.Clone(have), func(id int64) bool { return slices.Contains(want, id) })
	// Added before removed, so the group never drops below 2 routers and the routers that stay
	// keep their routes; except that the workflow checks the 29-router limit after every order, so
	// when adding first would pass it, just enough routers are removed first. On a failure, state
	// holds the routers the group has by then.
	first := min(max(len(have)+len(added)-peeringMaxRouters, 0), len(removed))
	if len(have)-first < 2 {
		resp.Diagnostics.AddAttributeError(path.Root("routers"), "Too many routers changed at once",
			fmt.Sprintf("A group holds 2 to %d routers after every order, so it can't go from these %d routers to the new %d in one apply. "+
				"Keep more routers in common, or change it in two applies.", peeringMaxRouters, len(have), len(want)))
		return
	}
	current := slices.Clone(have)
	save := func() {
		refs := make([]string, len(current))
		for i, id := range current {
			refs[i] = ref[id]
		}
		state.Routers, _ = types.SetValueFrom(ctx, types.StringType, refs)
		resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
	}
	remove := func(rs []int64) bool {
		for _, part := range batches(rs) {
			if ok, _ := r.order(ctx, map[string]any{"pcxAction": "remove", "pcxGroup": name, "pcxRouters": part}, "remove routers from the peering group", &resp.Diagnostics); !ok {
				return false
			}
			current = slices.DeleteFunc(current, func(id int64) bool { return slices.Contains(part, id) })
		}
		return true
	}
	if !remove(removed[:first]) {
		save()
		return
	}
	for _, part := range batches(added) {
		if ok, _ := r.order(ctx, map[string]any{"pcxAction": "add", "pcxGroup": name, "pcxRouters": part}, "add routers to the peering group", &resp.Diagnostics); !ok {
			save()
			return
		}
		current = append(current, part...)
	}
	if !remove(removed[first:]) {
		save()
		return
	}
	plan.ID = state.ID
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *peeringResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if !r.ready(&resp.Diagnostics) {
		return
	}
	var m peeringModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	timeout, d := m.Timeouts.Delete(ctx, peeringTimeout)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	groups, err := r.client.PeeringGroups(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Unable to read your peering groups", err.Error())
		return
	}
	if _, ok := groups[m.ID.ValueString()]; !ok {
		return // already gone
	}
	_, _ = r.order(ctx, map[string]any{"pcxAction": "delete", "pcxGroup": m.ID.ValueString()}, "delete the peering group", &resp.Diagnostics)
}

// ImportState imports a group by its name. Its design and hub can't be read, so the first apply
// adopts them from the configuration without recreating the group.
func (r *peeringResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !peeringName.MatchString(req.ID) {
		resp.Diagnostics.AddError("Invalid import ID", fmt.Sprintf("Import a peering group by its name, for example \"core\". Got %q.", req.ID))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), req.ID)...)
}
