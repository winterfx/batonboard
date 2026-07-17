-- Per-agent toggle for the daemon-side filesystem sandbox used when spawning
-- the agent CLI (claude). 1 = sandboxed (writes confined to the task workspace,
-- the agent dir, and ~/.claude), 0 = unrestricted. Default 1: secure default,
-- and it matches the prior always-on behavior so existing agents don't loosen.
ALTER TABLE agents ADD COLUMN sandbox INTEGER NOT NULL DEFAULT 1;
