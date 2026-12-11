-- Remove the header_update events stored before migration 000008 started
-- skipping them. They hold request credentials and only the header delta, so
-- nothing else is lost. Matching the text avoids a cast of the TEXT column to
-- jsonb, which would abort the migration on any row that is not valid JSON.
DELETE FROM event WHERE data LIKE '%"invocation_id":"header_update"%';
