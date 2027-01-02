terraform {}

resource "terraform_data" "this" {
  input = "network"
}

output "id" {
  value = terraform_data.this.id
}
