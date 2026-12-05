resource "terraform_data" "imported" {}

resource "terraform_data" "tainted" {
  provisioner "local-exec" {
    command = "exit 1"
  }
}
