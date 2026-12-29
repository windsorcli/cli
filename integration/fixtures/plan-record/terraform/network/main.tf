variable "size" {
  type = string
}

resource "terraform_data" "network" {
  input = var.size
}

output "id" {
  value = terraform_data.network.id
}
