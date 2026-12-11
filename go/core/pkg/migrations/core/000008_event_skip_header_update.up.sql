-- Python agents used to store every inbound request header, Authorization
-- included, in a session event with invocation_id "header_update". The stored
-- event was replayed into the session state of every later turn, so the next
-- caller on the session could read and use the previous caller's token.
--
-- Fixed agents no longer write these events, but agent images built before the
-- fix keep posting them, and so do the controller pods that still serve them
-- during a rolling upgrade or after a controller rollback. The block therefore
-- lives in the database: the trigger drops such an insert without an error
-- (RETURN NULL from a BEFORE ROW trigger skips the row). An agent on an old
-- image then gets no forwarded headers and fails closed until it is rebuilt.
--
-- The rows stored so far are removed by the next migration. It is a separate
-- file so that its table scan does not run under the lock CREATE TRIGGER takes,
-- which would stall every event insert for the length of the scan. The block
-- is committed first, so no such row can be stored between the two.
--
-- A header_update event is one whose top-level invocation_id is
-- "header_update". The text match alone is not enough: the same key and value
-- nested in a tool call or tool result would match it too. It stays as a cheap
-- first test, so that only the few rows passing it are parsed.
-- event_is_header_update then reads the top-level field. data is TEXT, so a
-- row that is not valid JSON makes the cast fail; such a row is not a
-- header_update event and is kept.
CREATE OR REPLACE FUNCTION event_is_header_update(event_data text) RETURNS boolean AS $$
BEGIN
    RETURN COALESCE((event_data::jsonb ->> 'invocation_id') = 'header_update', false);
EXCEPTION WHEN OTHERS THEN
    RETURN false;
END;
$$ LANGUAGE plpgsql IMMUTABLE;

CREATE OR REPLACE FUNCTION event_skip_header_update() RETURNS trigger AS $$
BEGIN
    IF event_is_header_update(NEW.data) THEN
        RETURN NULL;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS event_skip_header_update ON event;
CREATE TRIGGER event_skip_header_update
    BEFORE INSERT ON event
    FOR EACH ROW
    WHEN (NEW.data LIKE '%"invocation\_id":"header\_update"%')
    EXECUTE FUNCTION event_skip_header_update();
