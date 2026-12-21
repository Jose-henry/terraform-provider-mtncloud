---
subcategory: ""
page_title: "Authenticate to MTN Cloud"
description: |-
    A guide to obtaining client credentials and adding them to provider configuration.
---

# Authentication

The MTN Cloud provider offers a flexible means of providing credentials for
authentication. The following methods are supported, in this order, and
explained below:

- [Static credentials](#static-credentials)
- [Environment variables](#environment-variables)

## Static Credentials

!> **Warning:** Never write a password or token into a `.tf` file: it ends up in version control.
Pass it in a variable marked `sensitive`, set from a file kept out of version control
(`*.auto.tfvars`, ignored by git) or from `TF_VAR_<name>` environment variables.

The `url` must start with `https://`. The provider refuses `http://`, and refuses any redirect
that leaves https or goes to another server, so your credentials are never sent unencrypted.

### Username and Password

```terraform
variable "mtncloud_password" {
  type      = string
  sensitive = true
}

provider "mtncloud" {
  url      = "https://console.cloud.mtn.ng"
  username = "admin"
  password = var.mtncloud_password
}
```

### Subtenant Username and Password

Add `tenant_subdomain` to log in to a subtenant:

```terraform
variable "mtncloud_password" {
  type      = string
  sensitive = true
}

provider "mtncloud" {
  url              = "https://console.cloud.mtn.ng"
  tenant_subdomain = "subtenant1"
  username         = "admin"
  password         = var.mtncloud_password
}
```

### Access Token

```terraform
variable "mtncloud_access_token" {
  type      = string
  sensitive = true
}

provider "mtncloud" {
  url          = "https://console.cloud.mtn.ng"
  access_token = var.mtncloud_access_token
}
```

## Environment Variables

### Username and Password

Environment variable using a username and password can be provided by using the `MTNCLOUD_API_URL`, `MTNCLOUD_API_USERNAME` and `MTNCLOUD_API_PASSWORD` environment variables:

```terraform
provider "mtncloud" {}
```

Usage:

```terraform
$ export MTNCLOUD_API_URL="https://console.cloud.mtn.ng"
$ export MTNCLOUD_API_USERNAME="admin"
$ export MTNCLOUD_API_PASSWORD="<your password>"
$ terraform plan
```

### Subtenant Username and Password

Environment variable using a username and password can be provided by using the `MTNCLOUD_API_URL`, `MTNCLOUD_API_TENANT`, `MTNCLOUD_API_USERNAME` and `MTNCLOUD_API_PASSWORD` environment variables:

```terraform
provider "mtncloud" {}
```

Usage:

```terraform
$ export MTNCLOUD_API_URL="https://console.cloud.mtn.ng"
$ export MTNCLOUD_API_TENANT="subtenant1"
$ export MTNCLOUD_API_USERNAME="admin"
$ export MTNCLOUD_API_PASSWORD="<your password>"
$ terraform plan
```

### Access Token

Environment variable using an access token can be provided by using the `MTNCLOUD_API_URL` and `MTNCLOUD_API_TOKEN` environment variables:

```terraform
provider "mtncloud" {}
```

Usage:

```terraform
$ export MTNCLOUD_API_URL="https://console.cloud.mtn.ng"
$ export MTNCLOUD_API_TOKEN="<your access token>"
$ terraform plan
```