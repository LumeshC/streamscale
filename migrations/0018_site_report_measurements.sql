-- Phase 15.1: load time of a report's most important pages, measured in a browser. Additive: the rows
-- of kind 'browser' stand beside those of the pages they measure and hold the result in facts.
ALTER TABLE site_report_pages DROP CONSTRAINT IF EXISTS site_report_pages_kind_check;
ALTER TABLE site_report_pages ADD CONSTRAINT site_report_pages_kind_check
    CHECK (kind IN ('page', 'file', 'sitemap', 'probe', 'browser'));
