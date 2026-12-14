-- Stops skipping header_update events.
DROP TRIGGER IF EXISTS event_skip_header_update ON event;
DROP FUNCTION IF EXISTS event_skip_header_update();
DROP FUNCTION IF EXISTS event_is_header_update(text);
