package application

default allow := false

mode_allowed if input.authorizationMode == "RESOURCE_PREAUTH"

mode_allowed if {
    input.authorizationMode == "DOMAIN_AUTHORITY"
    input.authorityRole == "procurement-authority"
}

eligible if {
    input.principalDomain == "A"
    input.serviceRole == "supplier-service"
    input.facts.supplierId == "urn:grad:supplier:C"
    input.facts.currency == "CNY"
    input.facts.productId in {"urn:grad:product:P1", "urn:grad:product:P2"}
    input.facts.quantity > 0
    mode_allowed
}

allow if {
    eligible
    input.request.action == "quote.read"
    input.request.resource == "urn:grad:resource:C:quotes"
}

allow if {
    eligible
    input.request.action == "order.create"
    input.request.resource == "urn:grad:resource:C:orders"
    input.context.riskLevel == "NORMAL"
}
