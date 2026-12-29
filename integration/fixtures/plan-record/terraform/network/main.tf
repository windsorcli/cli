variable "size" {
  type = string
}

resource "terraform_data" "network" {
  input = var.size
}
