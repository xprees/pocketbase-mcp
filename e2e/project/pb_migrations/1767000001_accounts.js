// Accounts, a fake social provider and an already known app. All of it is only for this test.
migrate((app) => {
  const users = app.findCollectionByNameOrId("users")
  users.otp.enabled = true
  users.oauth2.enabled = true
  users.oauth2.providers = [{
    name: "oidc", displayName: "Acme ID", clientId: "c", clientSecret: "s",
    authURL: "http://localhost:3998/auth", tokenURL: "http://localhost:3998/token", userInfoURL: "http://localhost:3998/user",
  }]
  app.save(users)

  const settings = app.settings()
  settings.meta.senderAddress = "test@example.com"
  app.save(settings)

  for (const name of ["user", "mfa"]) {
    const account = new Record(users)
    account.setEmail(name + "@example.com")
    account.setPassword("1234567890")
    account.setVerified(true)
    account.set("name", name)
    app.save(account)
  }
  users.mfa.enabled = true
  users.mfa.rule = "name = 'mfa'"
  app.save(users)

  // As if the app's document had been fetched, so that the test needs no internet.
  const id = "https://app.example.com/client.json"
  const expires = Math.floor(Date.now() / 1000) + 36000
  const client = new Record(app.findCollectionByNameOrId("_mcpOAuthClients"))
  client.set("hash", $security.sha256(id))
  client.set("clientId", id)
  client.set("expires", expires)
  client.set("doc", {
    id, expires_at: expires, client_name: "Test App", application_type: "native",
    redirect_uris: ["http://localhost/callback"], grant_types: ["authorization_code", "refresh_token"],
    response_types: ["code"], token_endpoint_auth_method: "none", scope: "notes:read notes:write",
  })
  app.save(client)
}, () => {})
