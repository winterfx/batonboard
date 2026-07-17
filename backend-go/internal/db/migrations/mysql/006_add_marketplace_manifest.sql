-- Cache the parsed marketplace manifest ({"name":...,"plugins":[...]}) on the
-- source row. The shallow git clone under DataDir/marketplace-cache remains
-- the sync mechanism, but it sits on ephemeral storage (emptyDir in int), so
-- readers prefer this DB copy — sidebar/install-dialog listings and
-- preregister-name matching survive a pod restart without a re-clone. NULL
-- for rows not yet re-synced (readers fall back to local_path) and for repos
-- without a readable manifest.
ALTER TABLE marketplace_sources ADD COLUMN manifest_json MEDIUMTEXT;
