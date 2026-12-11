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
CREATE OR REPLACE FUNCTION event_skip_header_update() RETURNS trigger AS $$
BEGIN
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS event_skip_header_update ON event;
CREATE TRIGGER event_skip_header_update
    BEFORE INSERT ON event
    FOR EACH ROW
    WHEN (NEW.data LIKE '%"invocation_id":"header_update"%')
    EXECUTE FUNCTION event_skip_header_update();
