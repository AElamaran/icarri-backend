# Atlas configuration for the two databases. Run commands from backend/db.
#
#   atlas migrate apply --env core            # needs CORE_DATABASE_URL
#   atlas migrate apply --env payments        # needs PAYMENTS_DATABASE_URL
#   atlas migrate new   --env core <name>     # then write the SQL
#   atlas migrate hash  --env core            # after any change to a migration file
#   atlas migrate lint  --env core --latest 1 # flags destructive or locking changes (needs Docker)

variable "core_url" {
  type    = string
  default = getenv("CORE_DATABASE_URL")
}

variable "payments_url" {
  type    = string
  default = getenv("PAYMENTS_DATABASE_URL")
}

env "core" {
  url = var.core_url
  dev = "docker://postgis/16-3.4/dev"
  migration {
    dir = "file://core/migrations"
  }
}

env "payments" {
  url = var.payments_url
  dev = "docker://postgis/16-3.4/dev"
  migration {
    dir = "file://payments/migrations"
  }
}
