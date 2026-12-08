# Find a group by its name...
data "mtncloud_network_peering" "core" {
  name = "core"
}

# ...or by a router in it (its ID or name), or by a network it connects.
data "mtncloud_network_peering" "of_edge" {
  router = "edge-router"
}

output "core_networks" {
  value = { for n in data.mtncloud_network_peering.core.networks : n.name => n.cidr }
}
