-- +goose Up
ALTER TABLE client_actions ADD COLUMN failure_code TEXT NOT NULL DEFAULT '';

-- Restore the definitive failure for actions written before it became part of
-- the durable intent. Match the exact action recorded by the execution trace.
UPDATE client_actions AS action
SET failure_code = source.failure_code
FROM (
    SELECT DISTINCT ON (deployment_id, body->'output'->>'actionId')
        deployment_id,
        body->'output'->>'actionId' AS action_id,
        body->'output'->>'errorCode' AS failure_code
    FROM workbench_tool_trace
    WHERE domain_id='B' AND body->>'toolName'='create_order'
        AND body->'output'->>'decision'='DENY'
        AND COALESCE(body->'output'->>'errorCode','')<>''
    ORDER BY deployment_id, body->'output'->>'actionId', seq DESC
) source
WHERE action.deployment_id=source.deployment_id AND action.action_id=source.action_id
    AND action.status='FAILED';

-- +goose Down
ALTER TABLE client_actions DROP COLUMN failure_code;
