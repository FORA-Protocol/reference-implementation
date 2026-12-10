-- Reverse of 000055_agent_registrations.up.sql.
--
-- The Exchange's one-time step agent_registrations_to_current_seat copies the
-- registrations of an older deployment into this table and is recorded in
-- fora.one_time_steps, which 000054 created and which survives this down
-- migration. Its record describes the rows this migration drops, so it goes
-- with them: otherwise a second upgrade would recreate the table empty and the
-- Exchange would skip the step. No other record is touched.

DROP TABLE IF EXISTS fora.agent_registrations;

DELETE FROM fora.one_time_steps WHERE name = 'agent_registrations_to_current_seat';
