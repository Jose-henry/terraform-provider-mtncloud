# Decisions

Each entry records what was decided, why, and what it rules out. Change a decision by adding a new
entry that supersedes it, never by editing history.


## D-050 Credentials only over https; the SDK is patched in third_party/sdk (security review, 2026-12-16)
The Terraform go-live security review (MTN Cloud security, 2026-12-16) drove v0.12.1 against a fake
console: an `http://` url (T3) and an https answer redirecting to http on the same host (T4a) both sent
the token in clear text. Go keeps `Authorization` on a same-host redirect whatever the scheme.
- Both halves refuse a url that isn't `https://` at configure (`client.RequireHTTPS`). No loopback
  exception: the review's own T3 test runs on 127.0.0.1. Tests use TLS fakes and `secure = false`.
- The Framework client follows a redirect only to https on the first request's host
  (`client.SafeRedirect`), and never retries a refused one. Stricter than Go for other hosts too.
- MOS gets the same rules: its S3 client uses `SafeRedirect`, and an endpoint from Cypher or
  `MTNCLOUD_MOS_ENDPOINT` must be https (requests are signed with the keys; a captured signature
  replays within its window).
- The upstream SDK builds a new resty client per request with no option for a redirect policy, so
  it is vendored at v0.6.0 in `third_party/sdk` (`replace` in go.mod) with its patches listed in
  `third_party/sdk/mtncloud_patch.go`: the redirect policy, keeping its error, dropping the URL
  (it carries the login username) from transport errors, and two
  `fmt.Println(req.Body)` calls removed (they printed app and blueprint bodies, passwords included,
  to the plugin's output). Diff against the upstream tag to audit it. It leaves with the last legacy
  resource. Upstream files are kept byte-identical otherwise (not reformatted).
- Release hook runs `go mod verify`, not `go mod tidy`; govulncheck is pinned.
- HashiCorp dependency upgrades are held while HCSEC-2026-64 is open (Dependabot branches unmerged).
Rules out: auto-upgrading http to https (hides the mistake; the review asks for a refusal).

## D-049 Network peering goes through MTN's catalog item, read back from its labels (owner, 2026-12-08)
Owner: "go ahead with the peering ... through the catalog, but it should be robust enough for proper state
management, and operations". `mtncloud_network_peering` orders catalog item `pcx-peer` ("MTN Network
Peering", workflow PcxPeering.sh, MTN-Cloud-Service-Automation `VPC Peering (Operational)`), never the cloud
directly: the script uses cloud admin credentials a tenant never has, and its rules (overlaps, route limits,
ownership, add-before-remove) live there.
- **One order per action**, form values `pcxAction` (create/add/remove/delete; merge and list unused),
  `pcxNewGroup`, `pcxGroup`, `pcxDesign` (`mesh`/`hub`, shown as `full_mesh`/`hub_and_spoke`),
  `pcxRouters` (router IDs), `pcxHub`. Values from option lists 66 and 73 (read as master, 2026-12-08).
- **ID = the group's name.** The workflow knows a group only by name; its transit network is hidden from
  tenants. Documented exception to "the ID is the server's ID".
- **Read** = the `pcx-group:<name>` labels the script rewrites on every run on each network of a member
  router; members are the routers with such a network. Design and hub aren't readable: kept from state,
  changes recreate the group, import adopts them from config (RequiresReplaceIf skips an imported state).
  A stale label can only make an add refused ("already in group", nothing changed), never a wrong change.
- **Update** adds first, then removes, at most 20 routers per order (the script's limit). The script
  checks its 29-router cap after every order, so near the cap just enough routers are removed first. A
  failure saves the routers the group has by then.
- **A hub that left the group** is replaced (warning in the plan) only when its router no longer
  exists (`ListRouters`) and the plan names another hub that does; with the old hub still named, the
  plan stops ("Set hub to another router"). When the hub router exists but shows in no labelled network
  of the group, the plan warns (no replace) and says to order List, then `-replace` if List confirms;
  a warning, not an error, because an error would also stop that `-replace` (Terraform plans with the
  provider first; tested with a taint): the labels
  can't tell "left" from "networks unplugged" (MTN's README, "Hub gone": a failed console delete of the
  hub unplugs its networks and keeps it the hub), and replacing would delete a working group whose
  recreate fails ("router has none of your networks"). Review finding, 2026-12-08. Until 2026-12-08 the script refused
  every action on such a group, delete included, so the plan stopped; MTN's fix (automation repo
  cbb10b9) lets Delete through and still refuses add, remove and merge ("order Delete for this group,
  then create it again"). The replace goes on `routers`, which always differs then (Terraform core
  replaces only on a path that changes). A refusal with either wording ("is hub and spoke but its hub
  router has left it") tells the user to `terraform apply -replace`: the script can know before the
  labels do. The provider doesn't parse List output (a List is an order, about 50 s), so `hub` isn't
  set null from it; the labels are the only signal a tenant login has (a router's interfaces don't show
  its peering port, checked on a live router list), and a member with none of the tenant's networks
  can't be seen.
- **Deleting a router still in a group** (`mtncloud_router`): refused at apply, before the API call
  (`RouterPeeringGroups`: one read of the router and one per network, not full lists; the message
  says to order List if the labels are stale; a failed check is logged and the delete goes on),
  because MTN Cloud unplugs the router's networks and then fails ("ports still attached"). Seen live
  (2026-12-08): Terraform runs the delete of a router removed from the configuration *before* the
  update of the group that listed it (the update waits for the destroy; a 5-minute wait in Delete just
  timed out, so it was removed). With `lifecycle { create_before_destroy = true }` on the router, one
  apply updated the group first (34 s), then deleted the router (3 s), and the plan after was empty:
  the docs and the error recommend it. MTN's runs rewrite the labels at their end, so a router deleted
  after its group passes.
- Job output is read from the ordered item's own execution (`execution.id`), never the newest
  execution, so concurrent orders under one user can't be mixed up.
- **Create** refuses a name that exists (import instead); the hub goes in the first order. A create that
  fails after making the group keeps it in state, so the next apply replaces it. A create refused with
  "No changes were made." keeps nothing, so a group of that name made elsewhere meanwhile is never adopted.
- **Routers by ID or name** (owner asked, 2026-12-08): `routers` and `hub` take either. One router list
  per plan/apply resolves them; a value of only digits is an ID. A name shared by two routers, an unknown
  router, one router listed twice, or a hub outside the group fails at plan time. Orders always carry IDs.
  State keeps each router as written (ID or name) so the plan stays empty; routers added outside
  Terraform read back as IDs. A router renamed outside Terraform no longer matches its name: the plan
  fails with "no router named", and the fix is to write the new name or the ID.
  Review fixes (same day): a router made in the same apply has an unknown ID or a not-yet-found name at
  plan time, so plan checks only what it can and apply resolves again before any order. Rewriting the
  hub as the same router (ID for name) is an update with no order, not a new group; ModifyPlan decides
  this, since the framework lets ModifyPlan add replace paths but not remove them, and a plan
  modifier has no client (the schema comes from an unconfigured instance). A name another router
  takes later: Read writes that member as its ID, Update takes the members from MTN Cloud, and the
  "lost its hub" check looks only at the group's own routers. A mistyped new hub for an existing group
  stops the plan, since the replacement would delete the group before finding the name is wrong.
- Live QA 2026-12-08 (dev tenant, project admin, `tf-acc-pcx-*`): create 52 s, in-place swap 98 s,
  import adopts design with no order, empty plan after each, destroy removes the hidden transit too.
- **One peering order at a time** per provider (client key lock): the script has no lock, and a run
  recalculates every group sharing a router.

## D-048 A Docker cluster's hosts are `docker-worker`; the cloud's code is never shown (owner, 2026-11-19)
Owner: the cloud's role code for Docker hosts (the upstream product name plus "-node") "should never be shown,
even in the output or results of any operations, it should always be docker-worker".
- Where the tester got it: MTN's console (Add Member list, `cluster:<id>:<code>`), which the provider's own
  error pointed to. No released docs, examples or descriptions ever named it.
- `mtncloud_load_balancer_cluster_member`: `role = "docker-worker"`, sent on the wire as the code (`wireRole`;
  the constant lives in `internal/client`, marked allow-upstream-name). A configuration that writes the code is
  a plan-time error that doesn't repeat it. Schema version 1: a 0.11.2 state is upgraded before refresh or
  plan, so it never shows as drift or in a `-refresh=false` plan. Import takes the console's spelling and
  stores `docker-worker`. `lbCustomerText` rewrites the code in every load balancer message from MTN.
  Errors no longer send customers to the console's Add Member list.
- The code still travels in request bodies and member tags; neither reaches state, plans or logs (the client
  logs method, path, status only).
- Open: a failed Docker host build's last log lines (cluster errors) may contain the agent's install path,
  which carries the upstream name. Not rewritten: changing a path would make it wrong.

## D-047 A login only manages its own tenant; `tenant_id` is deprecated (owner, 2026-11-17)
Owner: "it should always get the user tenant id, besides this is not needed, provided they are using their
own credentials or token", and asked whether `tenant_id` is a security issue.
- CLI evidence (QA sub-tenant, 2026-11-17): `POST /api/users` with no `accountId` makes the user in the login's
  own tenant, which the customer role's "Users: Full" allows. Any `accountId` (the SDKv2 default was 1, the
  master) is checked against `admin-accounts`, so a sub-tenant got a 403 that didn't say why.
- `mtncloud_user` sends no `accountId`. AD and SAML identity sources need a tenant in the URL: it is read
  from `/api/whoami`. `tenant_id` on users, identity sources and network domains (where it was never sent)
  is deprecated; when set it must equal the login's tenant, or the apply is refused before any call.
- Not a hole on MTN's side: the API enforced it (403). But an argument that can only fail, or points at the
  master, is a trap and a confusing message; the provider never offers cross-tenant management. A master
  login managing sub-tenants is a separate, master-only feature if it is ever wanted (D-004).
- New data source `mtncloud_tenant` (from whoami) replaces copying the ID from the console.
- Removal of `tenant_id` waits for 1.0 (rule 10: deprecation period).

## D-046 Kubernetes autoscaling is fixed at build; manual scaling never calls the autoscaler (owner, 2026-11-11)
Owner: "manual autoscaling shouldn't depend on the autoscaler package". Sources: MTN's
`install-cluster-autoscaler.sh` and README (Manage Kubernetes), QA clusters 180 and 183.
- MTN's in-cluster autoscaler gets its min/max once, from `config.autoScalerConfig`, when the installer runs on
  the master during the build; it bakes them into a Deployment and a Secret. No API call changes them later.
- `POST /api/clusters/{id}/configure-autoscaler` is the platform's own autoscaler (package `mks-autoscaler`),
  which MTN's clusters don't have. It failed on 180 and 183, blocked the scaling, and flipped the top-level
  `autoScalerEnabled` off. The provider and client no longer call it (supersedes the 0.11.0 behaviour of
  holding the range at `worker_count` before scaling, and the group-id resend tried in this release).
- So: the create sends the range (flat keys, as before); `worker_count` changes only add or remove workers;
  adding, changing or removing `autoscaling` on a built cluster warns at plan and is refused at apply (rebuild to change it); an
  imported cluster adopts its configuration. Known gap: a cluster built without `autoscaling` has its
  autoscaler held at the built count, and it may remove an idle worker added above it.
- `worker_count` is at least 3 for Kubernetes when a cluster is built or the count changes (not a schema
  validator: a 0.11.0 cluster at 1 or 2 must still plan and destroy): every 1-worker QA build failed at the
  worker's join (177, 179, 181), and MTN's order builds 3. `autoscaling.min_nodes` may still be lower: the
  build starts at `worker_count`, and the autoscaler removes only idle workers.
- An imported cluster with `autoscaling` keeps its live workers: `worker_count` is adopted, not scaled to.
- 0.11.0 states may hold the private key `autoscaler_pending`; nothing reads it now, and it is harmless.

## D-045 Clusters: MTN's tested payload, and the Kubernetes sync defect isn't a failure (owner, 2026-11-11)
Source: `MTN-Cloud-Service-Automation/docs/morpheus-cluster-api-payloads.md` (clusters 170 Docker `ok`,
171 Kubernetes single-master; tenant 72, 2026-11-10). The payload follows it: volumes with `displayOrder`
and `sizeBytes`, first data disk named `docker-data` / `etcd-data` / `data`, no server `visibility`, no
empty `defaultRepoAccount`. The worker count stays in `server.nodeCount` (finding A).
Every Kubernetes cluster on MTN Cloud ends `error`, "No kube masters found", with every node provisioned
(finding B: a console inventory-sync defect). Owner: that must not fail Terraform. A cluster with that
message, `provisionComplete: true`, and every master (`/api/clusters/{id}/masters`) and worker
`provisioned` counts as healthy for create, scaling and in-place changes (`Cluster.Usable`,
`ClusterHealth.Healthy`). `status` shows the platform's value. Any other error or a failed node still fails.
Also: `root_datastore` (renamed `disk_datastore` in 0.11.1, and it also covers data disks without their own datastore) per node block (default `__DEFAULT__`, sent as `"auto"`); both kinds default to 3
workers or hosts; the project's default security group stays in the payload (owner).

## D-044 A lookup failure after a good order is a warning, not a failed apply (owner's fix list, 2026-11-06)
Refines the rule of 2026-10-30 that success is the workflow's result and what it made, running. When
the workflow succeeded and only the follow-up lookup failed (network, 5xx, login, unreadable answer),
Create warns and leaves the order in state, untainted. An error would taint it, and the next apply would
delete a working, billable VM and order a second one. A real timeout (the VM never appeared) still fails.
An app order in that state keeps private state (`app_unchecked`). Read fills `app_id` from the app that
holds the order's VMs in its project (never by name alone: app names repeat, an app has no project field,
and destroy deletes the saved app), and an app that failed then plans a replace, as it would have.
Accepted costs: `instance_statuses` may read `unknown` until the next refresh; config that indexes
`instance_ids` in the same apply fails once; an app that failed with no VM at all can't be told from
another project's, so it isn't adopted: every refresh warns, and it is cleaned up in the console.
Headings follow the same split: `Unknown`, `Invalid`, `No such` and `No ... set` mean the lookup worked
and the value isn't there; a failed lookup says `Couldn't check the <thing>`.

## D-001 Fork the upstream provider, rename everything (2026-10-26)
Start from the upstream Morpheus SDKv2 provider (MIT), moved whole into `internal/legacy`. The
product name is replaced everywhere: types `mtncloud_*`, env vars `MTNCLOUD_*`, docs "MTN Cloud".
Exceptions: the external SDK import (aliased `sdk`), the LICENSE notice, and API wire values marked
`mtncloud:allow-upstream-name`. Enforced by `scripts/check-names.sh` in CI.

## D-002 OpenStack only (2026-10-26)
MTN Cloud runs HPE Morpheus on OpenStack. Removed: AWS, Azure, vSphere, standard/MVM clouds and
instances, ARM and CloudFormation blueprints and spec templates, `cloud_datastore`,
`cloud_folder`. Kept: Kubernetes, Helm and Terraform blueprints and spec templates (not cloud-bound),
all integrations, and all appliance configuration. `TestProvider_RemovedTypesStayRemoved` keeps them
out.

## D-003 Registry `mtn/mtncloud`, code at repo root (2026-10-26)
Go module `github.com/mtn/terraform-provider-mtncloud`. Open: the registry needs a public GitHub
repo named `terraform-provider-mtncloud` under the publishing org, and the module path must match
it. Rename before the first release (Q5).

## D-004 Master-only features refuse at plan time (2026-10-26)
Appliance configuration resources work only for the master tenant. The provider calls
`/api/whoami` once at configure time. Master-only resources then return a plan-time error that says
which tenant you are logged in as. The API is never left to fail halfway through an apply. The
authoritative list of master-only types is pending from MTN (Q1).

## D-005 New resources use the Plugin Framework, muxed with legacy (2026-10-26, confirmed)
New and rewritten resources are written with terraform-plugin-framework and served alongside
`internal/legacy` (SDKv2) through terraform-plugin-mux. A resource moves out of legacy only when it
is rewritten with tests. No big-bang migration.

## D-006 Names and codes, not IDs, in user config (2026-10-26)
See [catalog-lookups.md](catalog-lookups.md). Resources resolve readable names and codes at plan
time, list data sources expose the catalog, and no numeric ID is hard-coded in Go.

## D-007 MOS is one resource: keys plus optional buckets (2026-10-26, design)
See [mtn-cloud-domain.md](mtn-cloud-domain.md#mos-mtn-object-storage). Customers see "MOS",
never "S3" (apart from "S3-compatible"). Key rotation is tenant-wide, so keys are adopted, never
silently re-ordered.

## D-008 Customer names for networking (2026-10-26)
Resources are `mtncloud_network` and `mtncloud_router`. Docs call them **MTN Network** and
**MTN Router**.

## D-009 Branch, PR, green CI, then merge (2026-10-26)
The first scaffold commit went straight to `main` (no code). From then on: work on a branch, open a
PR, and merge only when CI is green. Acceptance tests against MTN Cloud run only with explicit
approval and dedicated test credentials.

## D-010 Restore `mtncloud_cloud_datastore`; datastores are Cinder volume types (2026-10-26)
D-002 removed `cloud_datastore` as vSphere-only. The CLI capture (`datastores list`) shows that on
MTN Cloud every datastore is type `generic` on cloud `MTNNG_CLOUD_AZ_1`: one per project
(`__DEFAULT__`), plus `ENCR_AT_REST` (encrypted) and `_MULTIATTACH_` (shared volumes). These are the
OpenStack Cinder volume types. The owner wants all of them selectable, and more may be added later,
so nothing is hard-coded: users pick a datastore by **name** and the ID is resolved per project.
- The legacy data source is restored as-is (lookup by name or ID within a cloud).
- Planned `mtncloud_datastores` lists them for a project; `mtncloud_instance` volumes take
  `datastore = "<name>"` (default: the project's `__DEFAULT__`, sent as `datastoreId: "auto"`) with
  storage type `openstackVolume` (id 11). `openstackLocal` (id 12, not resizable) is the flavor disk.

## D-011 Images are OS instance types only; apps come from the catalog (2026-10-26)
`mtncloud_images` returns public OpenStack instance types with category `os`. App types (MK8S
master/worker, LAMP, Fortinet and similar) are ordered through catalog items; their instance types
are resolved internally only to build catalog orders.

## D-012 An instance takes several security groups (2026-10-26)
`security_groups` is a set of names, sent as `securityGroups: [{"id": N}, ...]`, as MTN's
FastCreateLinuxInstance.sh does. Order has no meaning, so it is a set (no diff churn).

## D-013 Load balancer is on hold (2026-10-26)
The owner has paused load balancer work. Captures show Octavia (type `octavia`) in use, but no LB
resource is designed or documented until the owner reopens it.

## D-014 Certificate verification is on by default (2026-10-26)
Owner's decision. `secure` now defaults to `true` in both mux halves; `secure = false` or
`MTNCLOUD_API_SECURE=false` opts out, with a warning on every run. Before this, the inherited
default skipped verification. Users of a console with a self-signed certificate must now set
`secure = false`: call it out in the first release notes.

## D-015 Provider `url` is Optional in the schema, checked in Configure (2026-10-26)
SDKv2 turns `Required` + `DefaultFunc` into Optional only when `MTNCLOUD_API_URL` is set, so the
schema changed with the environment and the Framework half could never match it reliably (the mux
needs identical provider schemas). Both halves declare `url` Optional and fail in Configure with a
clear message when neither the argument nor the env var is set. `TestMux_ProviderSchemasMatch`
guards the match.

## D-016 Lookups use the customer-safe endpoints (2026-10-26)
See [catalog-lookups.md](catalog-lookups.md). Admin endpoints return 403 for customer roles, so
every lookup uses the provisioning wizard's endpoints, verified with a sub-tenant login.

## D-017 MTN Network DNS defaults to MTN's resolvers (2026-10-26)
Owner's request. Customers almost always type MTN's resolvers into the console's create-network form
(it prints them as hints under the fields). `mtncloud_network` will declare `dns_primary` and
`dns_secondary` as **Optional with a schema default**: `102.88.134.41` and `102.90.109.125`. Users can
override either one, and neither is required. A default (not Optional+Computed) makes the plan show
the value that will be sent, and keeps the empty plan after apply. Validate both as IPv4 at plan time.
Defaults live in one constant pair in the network service package, with a comment pointing here, so a
resolver change is a one-line edit plus a CHANGELOG note (changing a default produces a diff for
existing networks that didn't set the attribute).

## D-018 The cloud is discovered, not hard-coded (2026-10-26)
MTN Cloud has one OpenStack cloud, `MTNNG_CLOUD_AZ_1` (id 4 today). Customers get 403 on
`/api/zones` but can read `/api/options/clouds`, which returns it. The provider discovers the
group and the cloud once per run (`client.Placement`) and errors, listing the choices, if there is
ever more than one. No cloud ID is written in Go (rule 4). Planned: an optional provider argument
`cloud` (by name) for when MTN adds a second availability zone. The registry docs name
`MTNNG_CLOUD_AZ_1` so users know what they're on. See [customer-permissions.md](customer-permissions.md).

## D-019 Security group default egress rules: kept, visible, removable, never waited for (2026-10-26)
OpenStack adds two allow-all egress rules (`0.0.0.0/0`, `::/0`) to every new group. MTN Cloud only
shows them after its sync with OpenStack, which can take a long time. Owner's direction: leave them in
place by default, let users see every rule and remove the defaults if they want, and **never poll for
the sync**. So:
- Default egress rules are recognised by their synced shape (`ruleType` `custom`, egress, any
  protocol, no port, `0.0.0.0/0` or `::/0`) and are never counted as drift of `rules`. A user's own
  allow-all rule is made through the API as `customRule`, so it never matches.
- `all_rules` (computed) lists every rule, with `default = true` on these two.
- `remove_default_egress = true` removes them. Because they arrive later, ModifyPlan marks
  `all_rules` unknown whenever the state shows a default, so the first apply after the sync deletes
  them. Before the sync there is nothing to delete and the plan is empty.
- Declaring a rule shaped like a default is a plan-time error (Neutron refuses duplicates).
- Consequence, documented on the attribute and in the example: a group with
  `remove_default_egress = true` still allows all outbound traffic from create until the first apply
  after the sync. Closing that gap would need a wait for the sync, which the owner ruled out.
- Create never adopts a group it didn't make: it refuses a name already used in the project (and
  points at import), and only after a lost reply (transport error or 5xx) looks the group up again.

## D-020 Catalog orders wait for their execution or provisioning, never for the sync (2026-10-26)
Owner's direction, for `mtncloud_project`, MOS and every catalog-order resource. Nothing ever waits
for what an order makes to sync into MTN Cloud (the project's resource pool, its default security
group): "they'll come when they do", and are read when they appear, like the default egress rules
(D-019). Networks and routers are ready when their create call returns.

What Create waits for depends on the inventory item the order creates (`/api/catalog/items/{id}`,
its `type.type`), from the API reference (`addcatalogorder`, `getcatalogitem`):
- **Workflow items** (project, MOS, VPN, firewall, NAT: API task executions): poll the item's
  execution to a terminal state, success or failure, and fail with the platform's own message.
- **Instance items**: poll the item until it links its instance, then the instance's provisioning
  status to `running` (done) or `failed`. The item's own status can stay "ordered" while the VM is
  still provisioning, so it alone isn't enough.
- **App (blueprint) items**: the same, with the app's status, which covers all its instances.

One poller in `internal/client` with exponential backoff and jitter, honouring `timeouts {}` and
`ctx`. To confirm before building: the item status values and where a workflow item exposes its
execution (a read of `/api/catalog/items` on an existing order, as a customer).

## D-021 Public registry address `jose-henry/mtncloud` (2026-10-27, superseded by D-037)
Supersedes the registry part of D-003. The owner chose the public Terraform Registry, where the
namespace is the GitHub owner of the repository (`github.com/Jose-henry/terraform-provider-mtncloud`).
Users write `source = "jose-henry/mtncloud"`; `main.go` serves `registry.terraform.io/jose-henry/mtncloud`.
The Go module path (`github.com/mtn/terraform-provider-mtncloud`) is internal and unchanged. Moving the
repo to an MTN GitHub org later changes the address, so users would update `source`; decide that
before many people depend on it.

## D-022 `mtncloud_project`: the order is the resource; no change, no destroy (2026-10-27)
Owner's choices. MTN's catalog has "Create Project" (type 10, a workflow on the appliance) and no
"Delete Project". Its workflow (`Project-ResourcePool.sh` in MTN-Cloud-Service-Automation) POSTs a
resource pool named `<projectName>-<tenant>` to `/api/zones/{cloud}/resource-pools`.
- **ID** is the catalog order item (`/api/catalog/items/{id}`), which exists the moment the order
  is placed; the pool only appears after the workflow and the sync. The item doesn't show the order's
  form, so `name`/`description` are kept as configured.
- **Create** orders, then polls the item's execution to success or error (D-020). Nothing waits for
  the sync: the docs tell users to allow up to an hour for the default security group, networks and
  floating IP pools. A failed execution keeps nothing (nothing was made); a result not known by the
  timeout keeps the order with a warning, so a retry never orders a second project.
- **Changes** to name or description are plan-time errors (the owner chose this over replace).
- **Destroy** is refused with an error that names the `removed` block and `terraform state rm`.
- Existing project items read `execution: null`, `status: ORDERED`. If new orders behave the same,
  Create ends at its timeout with the warning; B-015 checks this live.

## D-023 Load balancer back on the plan; cluster and datastore added (2026-10-27)
Owner's direction. Reopens D-013: `mtncloud_load_balancer` is planned again (Octavia; its API still
needs a capture before design). `mtncloud_cluster` and `mtncloud_datastore` join the planned
resources. Each needs the usual research (MTN Drive docs, Context7, a read-only capture) and an
approved plan before code.

## D-024 Master-only types removed (2026-10-27)
Owner's direction: the provider is for customers (sub-tenants), so the 36 resources and 12 data
sources that only the master tenant can use are removed: tenants and tenant roles, appliance,
backup, guidance, monitoring and provisioning settings, licenses, cluster packages, resource pool
groups, every policy, service plans, prices and price sets; and the cloud(s), cloud datastore,
resource pool, plan, policy/policies, price, price set and tenant(s) data sources. Supersedes the
master-only half of D-004 (master gating is no longer needed for these). `TestProvider_RemovedTypesStayRemoved`
keeps them out. The owner audits the remaining types next and names further removals.

## D-025 Owner's audit of the remaining types (2026-10-27)
Customers' Library holds automation, virtual images and integrations, plus forms, inputs and
option lists. Removed: instance types, layouts, node types, cluster layouts, templates, scripts,
security packages, blueprints, spec templates and catalog items (resources and lookups), the
Groovy/JavaScript/Python/jRuby task types their console doesn't offer, the cloud type and
provision type lookups, and the `cypher_secret` data source (replaced by `mtncloud_cypher`). Kept:
identity sources (customers use them). The full audit, answers and phased plan are in
[audit-2026-10-27.md](audit-2026-10-27.md).

## D-027 Provider-wide project, group and cloud (2026-10-28)

`project`, `group` and `cloud` on the provider block, or `MTNCLOUD_PROJECT`, `MTNCLOUD_GROUP`,
`MTNCLOUD_CLOUD` (owner: tfvars or env, no profile file). Order: the resource's value, then the
provider block, then the environment. None set is a plan-time error naming all three places.
- Resources: `project` on instance, network, router and security group; `group` on instance. They
  are Optional+Computed, and state keeps the value used, so a new default shows as a replacement.
- The fill is in each resource's `ModifyPlan` (`planmodifiers.FillDefault`), not an attribute plan
  modifier: the framework builds the schema on an unconfigured resource instance, so a modifier
  can't reach the client (found by test, 2026-10-28).
- `group`/`cloud` also choose among several when the account has more than one (`client.pick`);
  with one of each, nothing changes.
- Data source filters do **not** take the defaults: a filter is something the reader asks for, and
  a list that silently narrowed to the provider's project would hide resources.
- The legacy half declares the same three attributes so the mux schemas match; it doesn't read them.

## D-026 One typed resource per catalog item (owner, 2026-10-27)
Each orderable catalog item gets its own resource, named after the service (`mtncloud_mysql`,
`mtncloud_managed_database`, `mtncloud_kubernetes_cluster`, ...), not a generic order with an
inputs map: state then holds what the order created, so plan shows drift, destroy removes the right
thing, import works, inputs are validated at plan time, and each has its own docs page. One shared
core places the order, polls its execution, finds what it created and waits for it; two families:
execution only (project, MOS, NFS, SMB, Let's Encrypt SSL) and execution plus instance provisioning
(the items that deploy VMs). The shared VM inputs use `mtncloud_instance`'s attribute names.
Passwords are write-only arguments (never in state; Terraform 1.11 or newer, documented).
Not built: "Create Instance" (`mtncloud_instance` does it), "Trouble Ticketing" (not
infrastructure), and a generic `mtncloud_catalog_order`. Inputs per item:
[catalog-forms.md](catalog-forms.md). Each resource's order is confirmed with a CLI dry run first.


## D-028 Scope after the owner's review of phase 4 (2026-10-28)

- **Integrations are set up in the console.** The eight integration resources (Ansible, Ansible
  Tower, Chef, Docker registry, Git, Puppet, ServiceNow, vRO) are removed and kept out by
  `TestProvider_RemovedTypesStayRemoved`. The read-only lookups stay (`mtncloud_integration(s)`,
  `git_integration`, `ansible_tower_inventory`, `ansible_tower_job_template`, `chef_server`,
  `servicenow_workflow`, `vro_workflow`): the remaining tasks take integration IDs, and these are
  how a configuration finds them.
- **Catalog orders have no destroy**, exactly like `mtncloud_project`: destroy refuses with an error
  saying where to delete what the order made (the "Managed ..." items under Apps, VM items under
  Instances) and how to stop managing it (`removed` block or `terraform state rm`). Their inputs
  can't change after the order (plan-time error). NFS and SMB, which have their own update and
  delete orders, get real update and delete. MOS stays out until its key-rotation design (D-007) is
  approved: ordering it rotates the tenant-wide key.
- **SSL certificate:** a resource for internal certificates only, for now; the data sources exist.
- **Cluster and load balancer come last.** Clusters: Kubernetes and Docker cluster types only, MTN's
  layouts only. Load balancers follow a different path; the owner will send details first.
- **Tasks:** everything but the type updates in place, the name included (tested).
- **Cypher:** no `ttl`, or `0`, means no expiry (owner). Keys are stored with their size
  (`password/15/x`, `key/256/x`; platform docs via NotebookLM), so the provider uses one form.

## D-030 Kubernetes is self-managed; SIEM isn't a managed service (owner, 2026-10-29)
Owner: "those two are self managed". `mtncloud_managed_kubernetes` is renamed
`mtncloud_self_managed_kubernetes`. It is still an app (destroy goes through its app, D-029). The old
name was kept as a deprecated alias until D-040 removed it. `mtncloud_siem` keeps its name. It was never an app; it is
now listed with the security appliances. The spec flag `managed` is renamed `app`, since it means
"deleted through its app", not "managed by MTN".

## D-029 Catalog orders are destroyed through what they made (owner, 2026-10-28)

Reverses the "no destroy" part of D-028. The owner: "when a user does destroy for a catalog order
that under the hood is an app or instance, the destroy should go to delete it from the actual app
or instance api directly". The 29 catalog items' forms were read (captures `au-cat-<id>`): 23 ask
for a cloud, resource pool, plan, disks and networks, so they provision VMs (every typed order
resource except Let's Encrypt, including VPN, WireGuard, the Fortinet appliances and SIEM); the
other six are Trouble Ticketing, Create Project, MOS, SMB, NFS and Let's Encrypt.

- A workflow order's inventory item has `refType: Workflow` and no link to what it made, so
  `DELETE /api/catalog/items/{id}` alone (documented to deprovision linked instances) can't be
  relied on. Destroy deletes the order's instances (`instance_ids`, else found by name in the
  project), waits until they are gone, then deletes the inventory record (a failure there is only
  a warning).
- Managed services, Kubernetes included (owner: "mk8s kubernetes is an app"), are apps: the app
  named after the order and holding at least one of its instances is deleted with
  `removeInstances=on` (a name alone could be another project's app). Any other app is deleted only when
  every instance in it is the order's; a shared app is kept and only the order's instances go.
- Matching by name is exact: `<name>` only. (It also matched `<name>-<n>` for managed services'
  nodes until live QA showed MTN names them from its template, `<prefix>-MTN-CLOUD-MK8S-M-2`, and they
  are found through the app; the `<n>` match could only claim a user's own `db-2`. B-018 #2, 2026-10-31.)
  Destroy deletes only instances that match now: saved `instance_ids` narrow the name match, so a
  renamed VM, or one an older version claimed, is left alone.
- Destroy refuses, deleting nothing, rather than guess: a lookup that fails, a workflow still
  running past the delete timeout, an import not yet applied (`name` unknown), or nothing found.
- Let's Encrypt makes nothing deletable: destroy only removes it from state, with a warning that
  nothing was deleted (owner's answer).
- Inputs still can't change in place (D-028); `terraform apply -replace` now works, as destroy does.
- Not yet verified live: the managed services' app names and node names (no managed order has been
  placed in the test tenant).

## D-031 Load balancers go through one console task (owner, 2026-10-29)
Supersedes the API part of D-013 and D-023. MTN's load balancers are run by a console plugin, reached
by executing the public task with code `lboperate.terraform` (type `octaviaLbOperations`; id 450 in
production, but the client finds it by code, once per run) with the customer's own token:
`POST /api/tasks/{id}/execute` with `job.customOptions` (`action` plus string inputs) and `targetType:
appliance`, then `GET /api/job-executions/{id}` until it ends; the answer is the `executeTask` event's
`output` envelope (`success`, `action`, `error`, `retryable`, `result`). The plugin enforces tenancy,
so the provider never sends an account or user. Source: the plugin's
`docs/TERRAFORM-AGENT-GUIDE.md` and live reads on 2026-10-29 (`whoami`, `list`, `read`, `fip-options`;
dev-docs/api-research.md).
- The client retries, up to 4 times with growing waits, only runs that did nothing: the console's
  input timeout (`action` null), a job that ended without output, or `retryable: true`. Refusals are
  never retried. "not available to your tenant" (a network the tenant neither owns nor shares) is
  never treated as gone; "not found on this network" is not "deleted".
- A `read` takes 3 to 26 s, so data sources read each load balancer once per run
  (`LoadBalancerSnapshot`) and every listener, pool, member and monitor data source picks from it.
- The old `mtncloud_load_balancer(s)` record lookups read `/api/load-balancers`, which is empty on MTN
  Cloud (checked 2026-10-29); the new data sources replace them under the same names (breaking, noted
  in the CHANGELOG). The resources follow in the next slice.

## D-032 MOS is managed through its S3-compatible API, and buckets are also console records (owner, 2026-10-29)
Builds on D-007 (adopt the tenant's MOS keys, never order new ones). Customers get typed resources for
what MOS supports, not one `mtncloud_object_storage` resource: `mtncloud_mos_bucket`, its settings
(`_acl`, `_cors`, `_lifecycle`, `_logging`, `_object_lock`), `mtncloud_mos_object` and `_object_acl`,
with a data source for every one of them, plus `mtncloud_mos_buckets`, `_objects` and `_credentials`.
Sources: MTN's MOS docs and `RevalidateMOS.sh` (console record shape), the OneFS 9.15 S3 probe, and live
tests on 2026-10-29 (dev-docs/api-research.md, dev-docs/mos-capabilities.md).
- Keys come from Cypher (`secret/MOS-<tenant>_<user>_*`, `<tenant>` built as MTN's workflow builds it),
  or from `MTNCLOUD_MOS_ACCESS_KEY` / `_SECRET_KEY` / `_ENDPOINT`. Environment variables, not provider
  arguments, because both halves of the muxed provider must declare the same provider schema.
- Buckets show in the console (owner: "go with 1"). The console's own create (`createBucket: true`)
  fails on a node that hasn't seen the new bucket yet and leaves it orphaned, so the provider creates
  the bucket in MOS, waits until six reads in a row see it, then registers it with `createBucket:
  false`. A registration failure deletes the new, empty bucket again.
- Deleting a console record silently deletes every archive on it and never deletes the bucket in MOS
  (both seen live). So destroy refuses while an archive uses the bucket, empties it only with
  `force_destroy`, deletes it in MOS, then deletes the record.
- An existing bucket is never adopted on create: import it.
- Every MOS write is confirmed by reading until six reads in a row agree (`settle`), because the
  cluster takes a few seconds to show a change on every node.
- Object lock, retention and checksums are built and documented as normal features (owner: "dont say
  they are coming soon"). Until MTN enables them on the cluster, using them fails with a message that
  says so. What needs hardware or a redesign, and what only AWS has, is listed for the owner in
  dev-docs/mos-capabilities.md, not in customer docs.
- Uploading an object resets its ACL on S3, so a re-upload sends the object's current canned ACL with it.
- Settings writes to one bucket take turns (a per-bucket lock in the client): MOS stores a bucket's
  settings together, and two at once lost one live. A write that never appears is written again.
- Console records are matched on `bucketName` after one list call, not with `phrase`, whose fields
  aren't documented.

## D-033 Load balancer resources change one piece at a time (owner, 2026-10-29)
Builds on D-031. The load balancer and each listener, pool, member and health monitor are separate
resources, written with the plugin's piece actions (`listener-create`, `pool-update`, `member-add`,
`monitor-delete`, ..., and `loadbalancer-update` for the load balancer's own fields), never the
whole-load-balancer `update`, so a stale state can't delete a sibling. Source: the plugin's guide
sections 9.2 to 9.6 and a live write probe on network 114 (dev-docs/api-research.md).
- Every piece takes `network_id` and `load_balancer_id` explicitly: the task needs both, and a
  reference to `mtncloud_load_balancer.x.id` orders the work. Import paths are
  `<network_id>/<load_balancer_id>[/<pool_id>][/<piece_id>]`; a monitor is found by its pool.
- References between pieces are IDs (`default_pool_id`, `pool_id`), not names: piece names are optional
  and not unique, and the reference is what makes Terraform create the pool before its listener and
  delete it after. Names are for what Terraform didn't make: the `mtncloud_load_balancer*` data sources
  resolve a load balancer, pool or listener by name to its ID.
- Writes to one load balancer take turns (a per-load-balancer lock in the client): the plugin refuses
  a second save while one runs. After each write the client polls until the load balancer is no
  longer `PENDING_*`; `ERROR` fails the apply with the cloud's status. Each write drops the run's
  cached reads of that network (B-021).
- A create sends a random `requestId`; the plugin tags the new load balancer `mtncloud-req-<id>` and a
  retried create finds that one. The tag is the plugin's, so it never shows in `tags`.
- A new piece's ID comes from the answer's `piece.id` or, as the live plugin answers, from the step
  of its kind in `steps[]`.
- Name, description, tags and `enabled` change in place with `loadbalancer-update` (added by the
  plugin at the provider's request, 2026-10-29). A load balancer is created enabled; `enabled =
  false` is applied straight after the create. The VIP subnet and address can't change in the cloud:
  they replace it.
- Taking a listener's description or SNI references, or a member's health-check address or port,
  out of the configuration clears it in place (`""`, `[]`, null; plugin f577a90, guide 9.6). A
  TERMINATED_HTTPS listener must keep a certificate, so one without `tls_certificate_ref` is a
  plan-time error; removing the certificate from another listener replaces it. Optional+Computed
  settings with a cloud default keep their last value when removed, and say so.
- Piece creates send a `requestId` too (`tf` + 32 hex characters, one per create, the same on its
  retries); the plugin tags the piece `mtncloud-req-<id>` and answers a repeat with `existing: true`
  and the piece. So creates that time out or end with no output are retried; updates and deletes
  are not. Every create and update answers with `piece`; when it doesn't (a save that outlasted the
  plugin's 180 s wait), the piece is looked up on the load balancer by its tag first (then a monitor
  by its pool, a member by address and port, a listener by protocol and port), also when the write
  failed after the piece was made, so it is kept in state rather than left behind.
- The plugin answers a write with `pending: true` while its save job still runs, so an ACTIVE read
  straight after may be the load balancer as it was. Then the wait takes ACTIVE only after a
  PENDING_* read, or after 2 minutes without one.
- Members are external (`address` + `port`) in `mtncloud_load_balancer_member`. An instance is
  `mtncloud_load_balancer_instance_member` (2026-10-29): `member-add` with `instanceId` adds every
  address it has on the network as one group, tagged by the plugin, that its reconcile job keeps in
  step as the instance scales; the resource's ID is the instance ID, and it reads the group's members
  by that tag. One resource per instance and pool: `member-remove` removes the whole group, so create
  refuses an instance already in the pool and points to import. Port, weight and backup replace the group (the plugin sets them for the group on add,
  and new nodes take them). Cluster groups and pinned single nodes are not exposed yet.
- L7 policies are `mtncloud_load_balancer_l7_policy` (2026-10-29), with their rules as a set
  attribute: the plugin replaces every rule on an update, and a policy is never left with some of
  its rules (it rolls a new one back). Updates send the whole policy. `position` is Required. The
  cloud renumbers positions without gaps, so a policy can report a lower position than it was given:
  it was created first, or one above it was deleted. Read keeps the configured value then, which is
  the same order. A policy that really moved down reads higher, and one moved up pushes another down,
  so drift still shows. The plugin validates positions as unique against what the listener holds
  now (`LbTopology` validation), so a create or move onto a held position was refused (live QA t92).
  Since 2026-10-30 the plugin inserts and shifts, as the cloud API does (plugin 07b5e8d): a policy
  goes in at its position and the ones from there move down one. The client runs one apply's creates
  and moves on a listener in ascending position order (`l7Turn`: each waits 1.5 s for the others to
  start, then for lower ones to finish), which lands each policy where it is configured in one
  apply. The refusal mapping is gone. The read model carries each
  HTTP listener's policies (`l7policies_expanded`, rules in `rules_expanded`); a listener whose
  policies could not be read is an error, never "none".
- The floating IP is `mtncloud_load_balancer_floating_ip` (2026-10-29, guide 9.6.2): `fip-attach`
  with a pool (by name, resolved through `fip-options` at plan time) or a held address, `fip-detach`
  with `release`. Both are retry-safe in the plugin, so a lost answer is retried. Read uses the
  network's list row (`vip_floating`, read once per run); a confirmed "none", or another address, is
  removed from state. Create refuses a load balancer that already has an address: a pool attach would
  answer `existing` and adopt it, then release it on destroy. The row has no ID, so import can't check
  one; an import keeps the address on destroy (`release_on_destroy = false`) until the configuration
  is applied. `floating_ip_pool` always means a new address from that pool, so setting it replaces,
  also after an import (keep `floating_ip_id` in the configuration then). A private-state "imported"
  marker was tried and dropped: it could never be cleared when no update followed the import.

## D-034 Archives are typed resources on a MOS bucket (owner, 2026-10-29)
The platform's archive API (`/api/archives/buckets`, Context7 reference and the CLI's `archives`
commands; there are no MTN docs for it) is wrapped as `mtncloud_archive_bucket` plus data sources;
files and download links follow (slice 2). Live probe on the dev tenant: dev-docs/api-research.md.
- The bucket is named either way (owner: "use bucket name and id"): `mos_bucket` (its MOS name,
  matched on the console record's `bucketName`) or `mos_bucket_id` (the record ID, what
  `mtncloud_mos_bucket.id` is). Exactly one is set; ModifyPlan resolves the other at plan time, and
  a bucket made in the same run is resolved at create. The API can't move an archive, so another
  bucket replaces it.
- Archives are created private (`visibility: private`, no `accounts`): sharing with other tenants is a
  master-tenant job (D-004) and is left out. `public_url` (`isPublic`) is exposed, with the warning
  that anyone can then download the files.
- Names are unique across every tenant: create looks the name up first and says "import it"; after
  a lost answer it adopts the archive with that name on that bucket (rule 11).
- Deleting an archive deletes its files, also in MOS (live). Destroy refuses while `fileCount > 0`
  unless `force_destroy`, as `mtncloud_mos_bucket` does for objects.
- Slice 2 (2026-10-29): `mtncloud_archive_file`, `mtncloud_archive_file_link`, `mtncloud_archive_files`.
  The API has no checksum, so the file keeps the SHA-256 of what Terraform uploaded and compares the
  config's content with it at plan time; Read only sees a different size (then `content_sha256` is
  emptied and the next apply uploads again). Uploading to the same path keeps the file's ID (live),
  so a content change is an in-place update and links survive it. Create refuses a path that already
  holds a file, since the upload would overwrite it. Links can't be changed, so every argument
  replaces them; `expire_seconds` is Required so that a never-expiring public link is a choice. The
  create answer holds only the secret, so the link is found by it. An expired link is removed from
  state, and the next apply makes a new one. `archive` or `archive_id` (owner: "archive id support
  wont be bad too"), resolved at plan time like `mos_bucket`.

## D-035 A library scale threshold attaches through its own schedule resource (2026-10-31)
The owner asked for `mtncloud_scale_threshold` to attach to a VM. The only place the API takes a library
threshold is an instance schedule (`POST /api/instances/{id}/schedules`, `threshold.sourceThresholdId`);
the instance's own threshold (`PUT /threshold`) takes values only. Live QA (t108, 2026-10-31):
- Create copies the threshold's values into the schedule. The schedule keeps no link: neither the create
  answer nor a read returns `sourceThresholdId`.
- A later change to the threshold doesn't reach the schedule (max CPU 80 -> 70: the schedule kept 80).
- `PUT .../schedules/{id}` with `sourceThresholdId` copies the current values again; a PUT with only
  `endTime` changes only that.
So `mtncloud_instance_scale_schedule` is its own resource (one per window; it works for a VM from
`mtncloud_instance` or `mtncloud_instance_settings`, and a VM can have several) rather than a block on
the two instance resources, as the backlog first suggested. Read compares the copy with the library
threshold and, when they differ (or the threshold is gone), drops `scale_threshold_id` from state so the
plan sets it again and the update re-copies. `replace_triggered_by` on the threshold copies it in the
same apply. Import can't know the source threshold, so the first plan after it sets the ID once.
Review (2026-10-31): an update sends `sourceThresholdId` only when `scale_threshold_id` changed (or Read
dropped it), because the plan keeps the copied values otherwise and a threshold applied earlier in the same
run would make the result differ from the plan ("inconsistent result"). The known exception to "apply, then
`No changes.`": after an apply that changes a library threshold, the next plan updates the schedules that
copy it, unless they use `replace_triggered_by` (the documented way). Create adopts an existing schedule
only when times, zone and copied values all match, so it never takes over another config's schedule.

## D-043 Clusters: built only when healthy, changed only when healthy (owner, 2026-11-03)
A cluster resource finishes only when everything is done and working: the cluster `ok` and every worker
(Docker: host) `provisioned`, with the count asked for. The cluster's own status isn't enough: cluster 143
said `error` with every worker `provisioned`, and a cluster stays `ok` while a worker is added.
- **Create** fails on a failed cluster or node (MTN Cloud's message, the failed nodes named), and on a timeout.
  The cluster stays in state, tainted, so the next apply replaces it (owner's option A; option B, keep it
  untainted and check again, was declined). Docs tell users to raise `timeouts.create` when MTN Cloud is slow.
- **In-place changes** (name, description, labels, worker count, worker settings, autoscaling) are refused at
  apply, on a fresh read, unless `status` is `ok`. The plan only warns: `terraform destroy` first plans the
  configuration, and a plan error there stopped a destroy (QA t135: a config with `host_count = 2` against a
  `syncing` cluster). Destroy works in any state, and so does a replacement:
  the plan finds it itself, because the framework fills `RequiresReplace` only after the resource's
  ModifyPlan. `-replace` together with an in-place edit is refused while unhealthy.
- **Scaling** ends only when the cluster is healthy again with every new node ready. A node that fails ends
  the apply. A failed node isn't counted in `worker_count` (refresh), so the next plan shows the cluster
  short, and its apply removes the failed node and builds a new one.
- **One owner of the worker count.** Without `autoscaling` you own it: the autoscaler is held at min = max =
  `worker_count`, moved before workers are added, so it never removes one you added. With `autoscaling` the
  autoscaler owns it, and `worker_count` can't change after the build (a manual change would fight it),
  nor in the apply that adds `autoscaling` (the count moves first, in its own apply).
- **`min_nodes` is always sent.** The owner asked whether it could be left unset when autoscaling isn't
  chosen. No: MTN's `CreateCluster.sh` records that empty `minNodes`/`maxNodes` leave every worker's Cluster
  Finalize job queued forever (clusters 131 and 139), so min = max = `worker_count` stays.
- **Destroy** force-deletes, with infrastructure and associated instances (owner, 2026-11-03):
  `DELETE /api/clusters/{id}?removeResources=on&removeInstances=on&force=on`, taken from a CLI 9.0.0 dry run of
  `clusters remove --remove-resources on --remove-instances on -f` (`--curl`). `preserveVolumes` stays off.
  QA clusters 151 and 152 stayed `deprovisioning` for over 2 hours after a delete without `force`.
Supersedes the 2026-11-03 interim behaviour: a create timeout kept the cluster with a warning, and a scale on a
cluster without its autoscaler warned and carried on.

## D-042 Catalog orders take only what the console lets a user set (owner, 2026-11-02)
A field the order form hides or locks has no argument. The console never lets a user set one, so
neither does the provider. A test against the form snapshots enforces it
(`TestOrderSpecs_NoHiddenOrLockedArguments`). Defaults come from the live form only, never from
copies in the provider, and are sent as the console sends them:
- **Checkboxes:** a checkbox left out is the form's default, else `off`.
- **Name templates:** a hidden or locked name template (`${userInitials}-${accountId}-MTN-CLOUD-${type}-${sequence+0}`)
  is sent as it is, and the platform expands it when the workflow creates the VM (API reference: instance
  name patterns).

Without the template, MTN's scripts fall back to one fixed name ("Firewall", `FortiFirewall.sh` L14).
Such an item (spec `reports`) finds its VM from the workflow's output. Read live on 2026-11-02 from job
executions 32109, 32159–32161, 32359, 32362 and 32364, all seven scripts echo their
`POST /api/instances` response (`{"instance":{"id":N,...`) three times with one ID; SOPHOS prints the
console link. Supersedes B-034 #10's name-matching approach, and the backlog note that "Fortinet,
PfSense and WireGuard use the name sent": they do, but only because a name was sent that the console
never sends.

## D-041 Registry address back to `jose-henry/mtncloud` (owner, 2026-11-01)
Supersedes D-037. The registry never published 0.8.0 or 0.9.0 from the `mtncloud-mcs` organisation:
its listing is `jose-henry/mtncloud`, tied to `github.com/Jose-henry/terraform-provider-mtncloud`, and
nothing was listed under `mtncloud-mcs`, so `source = "mtncloud-mcs/mtncloud"` didn't resolve. The
owner moved the repository back to `Jose-henry` (same name). `main.go`, the docs and the examples use
`jose-henry/mtncloud` again. The Go module path is unchanged.

## D-040 Old names removed: nothing is in production (owner, 2026-11-01)
Owner: "remove the alias, and note of deprecation, and not any major version, terraform is still in
development so not in prod yet." `mtncloud_managed_kubernetes` (D-030) and `mtncloud_vpn_service` (the
PfSense rename) are no longer registered, and the `moved {}` support for them (`MoveState`) is gone.
Rule 10 (state upgraders, SemVer, deprecation periods) applies from the first production release.
`mtncloud_managed_kubernetes` is free for the cluster-API Kubernetes resource (B-035), with Docker
clusters as their own resource.
## D-039 Workflow runs and deployments: a run is a resource, a deploy's run decides (owner, 2026-11-01)
The owner asked for instance workflows and deployments (B-014). Read first: Context7 (deploys,
processes), the CLI PDF, MTN's `Linux Operations/CreateLinuxUser.sh`, and live probes as the customer.
- **`mtncloud_instance_workflow`** runs an operational workflow (by name) on instances when created
  and again when the workflow, instances, inputs, secret inputs or `triggers` change. Password fields
  must go in `secret_inputs` (sensitive), which plan time checks against the workflow's form, along
  with unknown and missing required fields. A run isn't an object MTN Cloud keeps, so there is no
  import and destroy undoes nothing. A run that fails with no output on a VM made without the agent
  says so: live, "Create Linux User Git" on an agentless VM ended `error` after 4 minutes, with nothing
  in its events.
- **Deployments** are four resources: `mtncloud_deployment`, `mtncloud_deployment_version` (`file`,
  `git` or `fetch`), `mtncloud_deployment_file` (top level only: MTN Cloud answers 500 for listing or
  deleting files in a folder), and `mtncloud_instance_deploy`. Everything but the parents changes in
  place. An existing deployment, version or file is never taken over: the create names it for import.
- **A deploy's run decides, not its status.** MTN Cloud marks a deploy `committed` even when the
  instance's `deploy` process failed (live: "Failed to build deploy config. This Container Node Type
  may be missing a deploy folder configuration."). The apply waits for that process and fails with its
  message. Read treats a failed run as not deployed, so the next plan deploys again. The process is
  matched by time: the first `deploy` process on the instance that started at or after the deploy's
  `dateCreated` (live, 4–5 s later; 2 s skew allowed).
- **Known platform gap:** MTN's standard images have no deploy folder, so deploys to them fail
  until MTN configures one on the node types (an MTN admin change). The resource says so in its
  description.

## D-038 What MTN Cloud can't change is refused at plan time, never replaced (owner, 2026-10-31)
Supersedes the 2026-10-30 rule that a changed catalog-order input orders it again. Owner: things
that have no way to change after creation "shouldn't be editable", like key pairs; "dont reinvent
things". So:

- **In place where the API can:** instance disks (grow, add, remove one, named), cards, plan,
  scale; `mtncloud_instance_settings` disks the same way (shared `planVolumes`); load balancer
  instance-member `weight`/`backup` (`member-update`); a load balancer's floating IP (detach, then
  attach: a pool, a held ID, or the address itself; a failed attach puts a kept old address back);
  Cypher `value`/`ttl` (Cypher overwrites a key).
- **Refused at plan time** (`planmodifiers.SetAtCreate`, `RefuseChange`; legacy `setAtCreate` in
  `CustomizeDiff`), with the value to set back and how to get a new one: instance hostname, group,
  project, image, datastore, domain, `env_vars` (value never shown), agent, create-user, first
  network; router name; network CIDR, IPv6, project; security group project; bucket name, prefix,
  object lock; object key; archive path; link expiry; share name; generated Cypher settings; LB
  protocols, ports, member address/subnet, monitor type, VIP; key pair name and keys; credential
  type and store; user tenant and `password_expired` (the update body has neither); SAML tenant.
- **Catalog orders** are placed once: a changed input is refused, never ordered again. Plan,
  labels, security groups, floating IP and data disks of the VMs an order made change through
  `mtncloud_instance_settings`, which the error names. A failed order still re-orders (it is broken,
  like a VM deleted outside Terraform), and `-replace` still works (no value changes).
- **Still replaced:** parent references (`network_id`, `instance_id`, `load_balancer_id`, ...):
  the child must follow its parent. Security group rules: the cloud has no rule update, and the
  console's PUT changes only its own record (live 2026-10-31: the rule kept its cloud ID while the
  console showed the new port), so using it would show one port while the firewall enforces
  another. The description suggests `create_before_destroy`.
- **Target orders** follow their instance: a new `instance_id` places the order again (its destroy
  deletes nothing), so a replaced instance never strands it (review, 2026-11-01).
- **Irreversible side effects take the safe side:** a load balancer floating IP swap releases the
  old address only when state and plan both say `release_on_destroy = true`.
- **FortiADC is a Heat order** like SOPHOS (`Fortinet/FortiADCheat.sh` names the VM
  `<initials>-<account>-MTN-CLOUD-FADC001-<n>` and reports it). Live 2026-10-31: the order's VM was
  never found by name, so destroy left it, and its floating IP kept QA's router from being deleted.
- **Task type:** fixed. `PUT /api/tasks/{id}` answers success but keeps the type, by code or by ID,
  and `tasks update` has no type option (live 2026-10-31, task 457, deleted).

## D-037 Registry address `mtncloud-mcs/mtncloud` (2026-10-31, superseded by D-041)
Supersedes D-021. The owner moved the repository to the `mtncloud-mcs` GitHub organisation
(`github.com/mtncloud-mcs/terraform-provider-mtncloud`) to make the provider official. `main.go` serves
`registry.terraform.io/mtncloud-mcs/mtncloud`, and the docs and examples use that source. The address
in `main.go` only matters in debug mode, and moved state matches any `*/mtncloud` source, so a release
works under either namespace. Publishing under `mtncloud-mcs` waits for the owner: the org's GPG key,
the registry listing, and HashiCorp's answer on the old `jose-henry/mtncloud` listing. The Go module
path stays `github.com/mtn/terraform-provider-mtncloud` (internal).

## D-036 Power schedules: a schedule resource plus a per-instance attachment (owner, 2026-10-31)
The owner asked for power scheduling to be finished: only a data source existed. Built from the API
reference (Context7: `POST/PUT/DELETE /api/power-schedules`, `PUT /api/instances/{id}` with
`powerScheduleType`, `add-instances`/`remove-instances`) and live probes (t114, schedule 5 on QA VM 4652):
- `mtncloud_power_schedule` holds the weekly hours. Each day is an optional `{ on, off }`; a day left out
  runs all day (00:00-24:00, the API's and console's default) and reads back as left out, so there is no
  churn. Off all day is 00:00-00:00. The provider sends every day on every write, because the API's PUT
  keeps fields it isn't sent. `stop_only` maps `scheduleType` `power off`.
- `mtncloud_instance_power_schedule` (ID = instance ID) attaches one VM with `PUT /api/instances/{id}`
  `{instance: {powerScheduleType: <id>|null}}`: only that field is sent, and an instance update without
  it keeps the schedule (live). It is read back from the instance's `powerSchedule.type.id`. A separate
  resource, like D-035, so `mtncloud_instance` and its schedule don't fight, and it works on VMs from orders.
- Live facts: minutes are kept; off before on is refused (400), so it is checked at plan time; the time
  zone is stored as sent (read keeps the config's spelling when only case differs); an empty description
  clears it; a schedule in use can't be deleted (400 "currently in use"), and Terraform's dependency order
  removes attachments first.
- The customer role has `scheduling-power: full`.
- Review (2026-10-31): no adoption. Names aren't unique and identical settings don't prove ownership (two
  configs with one standard schedule would share an ID), so Create refuses a name that exists and gives the
  import command. The attachment keeps the schedule it set in private state, so destroying it after the VM was
  moved to another schedule in the console leaves that one alone. `description = ""` is refused (leave it
  out), `time_zone` is checked against the IANA names, and a day known only after apply is checked by MTN Cloud.

