variable "network_id" {
  type = string
}

variable "token" {
  type      = string
  sensitive = true
}

resource "terraform_data" "app" {
  input = {
    network = var.network_id
    token   = var.token
  }
}
