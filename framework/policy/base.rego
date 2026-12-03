package framework

default allow := false

allow if {
    input.verification.identity
    input.verification.task
    input.verification.path
    input.verification.constraints
    input.verification.beforeDeadline
    input.context.fresh
    input.context.riskLevel in {"NORMAL", "ELEVATED"}
}
