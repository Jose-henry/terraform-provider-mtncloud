variable "user_password" {
  description = "The user's console password"
  type        = string
  sensitive   = true
}

variable "user_linux_password" {
  description = "The user's Linux password"
  type        = string
  sensitive   = true
}

variable "user_windows_password" {
  description = "The user's Windows password"
  type        = string
  sensitive   = true
}

resource "mtncloud_user" "tf_example_user" {
  username              = "tftest"
  first_name            = "terraform"
  last_name             = "test"
  email                 = "test@test.local"
  password              = var.user_password
  password_expired      = true
  role_ids              = [19, 10]
  receive_notifications = true
  linux_username        = "testuser"
  linux_password        = var.user_linux_password
  windows_username      = "testuser"
  windows_password      = var.user_windows_password
}
