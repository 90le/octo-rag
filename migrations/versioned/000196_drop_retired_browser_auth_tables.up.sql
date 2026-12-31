-- Structural drop-table migration for the three retired BrowserSkill authorization
-- tables introduced in 000093_browser_authorization. Active code no longer reads or writes them.
-- For production rollback, restore the pre-upgrade consistency recovery point. Never run down.sql.
DROP TABLE IF EXISTS browser_task_interruptions;
DROP TABLE IF EXISTS browser_pairings;
DROP TABLE IF EXISTS browser_devices;
