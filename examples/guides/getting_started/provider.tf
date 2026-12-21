terraform {
  required_providers {
    mtncloud = {
      source  = "jose-henry/mtncloud"
      version = "~> 0.12.2" # 0.12.2 refuses http:// and unsafe redirects
    }
  }
}

# Credentials come from the environment (see below), so none are written here.
provider "mtncloud" {
  url = "https://console.cloud.mtn.ng"
}
