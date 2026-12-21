variable "api_key" {
  description = "The API key"
  type        = string
  sensitive   = true
}

resource "mtncloud_credential" "tf_example_credential_api_key" {
  name        = "tf_example_credential_api_key"
  description = "terraform credential example for api key"
  enabled     = true
  type        = "api-key"
  api_key     = var.api_key
}
