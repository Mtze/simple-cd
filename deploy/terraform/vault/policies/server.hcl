# simple-cd-server: the server reads its own secret and nothing else.
path "${mount}/data/${prefix}/server" {
  capabilities = ["read"]
}
