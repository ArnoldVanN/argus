-- Modify "workers" table
ALTER TABLE "workers" ADD COLUMN "region" character varying NOT NULL DEFAULT 'home';
