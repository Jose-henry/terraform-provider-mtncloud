variable "api_key" {
  description = "The API key"
  type        = string
  sensitive   = true
}

resource "mtncloud_credential" "tf_example_credential_username_api_key" {
  name        = "tf_example_credential_username_api_key"
  description = "terraform credential example for username api key"
  enabled     = true
  type        = "username-api-key"
  username    = "admin"
  api_key     = var.api_key
}
