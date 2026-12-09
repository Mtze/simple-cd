# simple-cd-admin: for people and CI that maintain the secrets.
path "${mount}/data/${prefix}/*" {
  capabilities = ["create", "update", "read", "delete"]
}

path "${mount}/metadata/${prefix}/*" {
  capabilities = ["list", "read", "delete"]
}
