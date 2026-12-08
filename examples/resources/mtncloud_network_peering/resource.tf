# Three routers, in one project or several, whose networks reach each other directly.
resource "mtncloud_network_peering" "core" {
  name    = "core"
  routers = [mtncloud_router.web.id, mtncloud_router.data.id, mtncloud_router.ops.id]
}

# Routers made in the console, picked by name. A name must match exactly one router; use the ID otherwise.
resource "mtncloud_network_peering" "legacy" {
  name    = "legacy"
  routers = ["finance-router", "hr-router"]
}

# Many routers: all traffic goes through one hub router.
resource "mtncloud_network_peering" "branches" {
  name    = "branches"
  design  = "hub_and_spoke"
  hub     = mtncloud_router.hub.id
  routers = concat([mtncloud_router.hub.id], [for r in mtncloud_router.branch : r.id])
}

# A router in a group: create_before_destroy lets one apply drop it from the group and then delete it.
resource "mtncloud_router" "web" {
  name     = "web"
  networks = [mtncloud_network.web.id]

  lifecycle {
    create_before_destroy = true
  }
}
