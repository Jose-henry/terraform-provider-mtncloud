variable "credential_password" {
  description = "The password"
  type        = string
  sensitive   = true
}

resource "mtncloud_credential" "tf_example_credential_username_password_keypair" {
  name        = "tf_example_credential_username_password_keypair"
  description = "terraform credential example for username password key pair"
  enabled     = true
  type        = "username-password-keypair"
  username    = "admin"
  password    = var.credential_password
  key_pair_id = 22
}
