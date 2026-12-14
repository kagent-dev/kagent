-- Remove the header_update events stored before migration 000008 started
-- skipping them. They hold request credentials and only the header delta, so
-- nothing else is lost.
--
-- The test is the one the trigger of migration 000008 applies. CASE fixes the
-- order: the text match runs first, and only the rows passing it are parsed by
-- event_is_header_update, which keeps a row that is not valid JSON.
DELETE FROM event
WHERE CASE
    WHEN data LIKE '%"invocation\_id":"header\_update"%' THEN event_is_header_update(data)
    ELSE false
END;
