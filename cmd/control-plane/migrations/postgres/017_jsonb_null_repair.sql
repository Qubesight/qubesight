-- Repairs NOT NULL jsonb columns that carry the JSON null ('null'::jsonb) value.
-- Older versions wrote nil slices as JSON null (e.g. alert_rules.regulations). Because this value is not SQL NULL it passes the constraint,
-- but on restore from a backup (json_populate_recordset) it turned into NULL and violated the NOT NULL constraint. It is replaced with the column's own default
-- (an empty object if none); idempotent.
DO $$
DECLARE
    r RECORD;
BEGIN
    FOR r IN
        SELECT c.table_name, c.column_name, c.column_default
        FROM information_schema.columns c
        JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name AND t.table_type = 'BASE TABLE'
        WHERE c.table_schema = 'public' AND c.data_type = 'jsonb' AND c.is_nullable = 'NO'
    LOOP
        EXECUTE format('UPDATE public.%I SET %I = %s WHERE %I = ''null''::jsonb',
            r.table_name, r.column_name, COALESCE(r.column_default, '''{}''::jsonb'), r.column_name);
    END LOOP;
END $$;
