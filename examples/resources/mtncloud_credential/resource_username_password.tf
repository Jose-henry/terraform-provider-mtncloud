variable "credential_password" {
  description = "The password"
  type        = string
  sensitive   = true
}

resource "mtncloud_credential" "tf_example_credential_username_password" {
  name        = "tf_example"
  description = "terraform example"
  enabled     = true
  type        = "username-password"
  username    = "admin"
  password    = var.credential_password
}
