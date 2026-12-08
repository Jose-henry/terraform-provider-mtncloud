# Every peering group you have.
data "mtncloud_network_peerings" "all" {}

# Only the groups a network is in.
data "mtncloud_network_peerings" "app" {
  network = "app-net"
}

output "group_names" {
  value = data.mtncloud_network_peerings.all.names
}
