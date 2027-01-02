terraform {}

variable "network_id" {
  type = string
}

resource "terraform_data" "this" {
  input = var.network_id
}

output "network_id" {
  value = terraform_data.this.output
}
