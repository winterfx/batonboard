-- Record the daemon's build version (from its `register` frame) on the runtime
-- row so the server can tell the portal when a daemon is older than the server
-- it's paired with — server and daemon ship from the same release tag, so the
-- server's own version is the expected daemon version.
ALTER TABLE runtimes ADD COLUMN daemon_version TEXT;
