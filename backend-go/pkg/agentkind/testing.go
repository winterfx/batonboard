package agentkind

// BeginRunForTest opens a beginRun window on the given codexHome with nil cfg
// and no seed (no config.toml writes, just refcount bookkeeping). The returned
// end func closes it.
//
// Test-only: allows packages outside agentkind to make CodexHomeActive return
// true for a given home without spawning a real codex process.
func BeginRunForTest(codexHome string) (end func(), err error) {
	lock, _, err := codexHomes.beginRun(codexHome, nil, "")
	if err != nil {
		return nil, err
	}
	// beginRun returns the lock held — release it immediately (we don't need the
	// write→spawn serialisation; we only want the active-run refcount to be > 0).
	lock.Unlock()
	return func() {
		_ = codexHomes.endRun(codexHome, false)
	}, nil
}
