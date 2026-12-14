terraform {
  required_providers {
    marquire = {
      source = "harehare/marquire"
    }
  }
}

# Set MARQUIRE_URL and MARQUIRE_TOKEN, or endpoint and token here.
provider "marquire" {}

resource "marquire_database" "docs" {
  name = "docs"

  config = {
    timeout_s      = 30
    rate_limit_rps = 100
    access_log     = true
  }
}
