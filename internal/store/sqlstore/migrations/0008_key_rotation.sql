-- Rotating an instance's key without a restart. next_data_key is accepted by the instance from
-- the moment the agent applies key_epoch, and becomes data_key (what the gateway presents) once
-- it has; prev_data_key stays accepted for a grace period after that.
ALTER TABLE instances ADD COLUMN next_data_key TEXT NOT NULL DEFAULT '';
ALTER TABLE instances ADD COLUMN prev_data_key TEXT NOT NULL DEFAULT '';
ALTER TABLE instances ADD COLUMN revoke_old INTEGER NOT NULL DEFAULT 0;
ALTER TABLE instances ADD COLUMN key_epoch INTEGER NOT NULL DEFAULT 0;
ALTER TABLE instances ADD COLUMN observed_key_epoch INTEGER NOT NULL DEFAULT 0;
ALTER TABLE instances ADD COLUMN keys_rotated_at INTEGER;
