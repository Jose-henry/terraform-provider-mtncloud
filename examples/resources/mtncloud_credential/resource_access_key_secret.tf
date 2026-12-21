variable "access_key" {
  description = "The access key"
  type        = string
  sensitive   = true
}

variable "secret_key" {
  description = "The secret key"
  type        = string
  sensitive   = true
}

resource "mtncloud_credential" "tf_example_credential_access_key_secret" {
  name        = "tf_example_credential_access_key_secret"
  description = "terraform credential example for access key and secret key"
  enabled     = true
  type        = "access-key-secret"
  access_key  = var.access_key
  secret_key  = var.secret_key
}
