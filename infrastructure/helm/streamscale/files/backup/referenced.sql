-- Every object-store key the database references: each *_object_key column of every table, and
-- live rows of extraction_objects. Used by backup-db.sh and restore-check.sh.
SELECT string_agg(format('SELECT %I AS k FROM %I WHERE %I IS NOT NULL', column_name, table_name, column_name), ' UNION ' ORDER BY table_name, column_name)
       || ' UNION SELECT object_key FROM extraction_objects WHERE state = ''live'' ORDER BY 1'
  FROM information_schema.columns
 WHERE table_schema = 'public' AND column_name LIKE '%object_key' AND table_name <> 'extraction_objects'
\gexec
