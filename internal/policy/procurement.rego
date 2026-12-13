package grad.procurement

import rego.v1

default decision := {"code": "POLICY_DENIED"}

eligible if {
    input.actorDomain == "B"
    input.role == "buyer"
    input.business.total > 0
}

decision := {"code": "ALLOW"} if {
    eligible
    input.action == "quote.read"
    input.risk in {"NORMAL", "ELEVATED"}
}

decision := {"code": "ALLOW"} if {
    eligible
    input.action == "order.create"
    input.risk == "NORMAL"
    input.constraints["business.amount"].max > 0
    input.business.total <= input.constraints["business.amount"].max
}

decision := {"code": "POLICY_DENIED", "reason": "AMOUNT_LIMIT_EXCEEDED"} if {
    eligible
    input.action == "order.create"
    input.risk == "NORMAL"
    input.constraints["business.amount"].max > 0
    input.business.total > input.constraints["business.amount"].max
}

decision := {"code": "POLICY_DENIED", "reason": "TASK_RISK_ELEVATED"} if {
    eligible
    input.action == "order.create"
    input.risk == "ELEVATED"
}

decision := {"code": "POLICY_DENIED", "reason": "TASK_RISK_BLOCKED"} if {
    eligible
    input.action in {"quote.read", "order.create"}
    input.risk == "BLOCKED"
}
