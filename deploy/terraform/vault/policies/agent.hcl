# simple-cd-agent: a target agent reads the secret of the target in its entity's metadata,
# the freeze switches, and fetches the identity token it shows to the server.
# An entity without the metadata reads nothing.
path "${mount}/data/${prefix}/targets/{{identity.entity.metadata.target}}" {
  capabilities = ["read"]
}

path "${mount}/data/${prefix}/targets/{{identity.entity.metadata.target}}/_freeze" {
  capabilities = ["read"]
}

path "${mount}/data/${prefix}/_freeze" {
  capabilities = ["read"]
}

path "identity/oidc/token/simple-cd-agent" {
  capabilities = ["read"]
}
