package grad.procurement

import rego.v1

default decision := "POLICY_DENIED"

eligible if {
    input.actorDomain == input.responsibleDomain
    input.responsibleDomain == "B"
    input.role == "buyer"
    input.total > 0
}

decision := "ALLOW" if {
    eligible
    input.action == "quote.read"
    input.risk in {"NORMAL", "ELEVATED"}
}

decision := "ALLOW" if {
    eligible
    input.action == "order.create"
    input.risk == "NORMAL"
    input.maximum > 0
    input.total <= input.maximum
}

decision := "AMOUNT_LIMIT_EXCEEDED" if {
    eligible
    input.action == "order.create"
    input.risk == "NORMAL"
    input.maximum > 0
    input.total > input.maximum
}
