-- name: RecordOneTimeStep :execrows
-- Records that the step has run. Zero rows means it had run already; the caller
-- runs the step only when this returns one, in the same transaction.
INSERT INTO fora.one_time_steps (name) VALUES ($1)
ON CONFLICT (name) DO NOTHING;
