-- Runs once, when the local Docker volume is first created.
-- Production databases are created by Terraform on Cloud SQL.
CREATE DATABASE msr_core ENCODING 'UTF8' TEMPLATE template0;
CREATE DATABASE msr_payments ENCODING 'UTF8' TEMPLATE template0;
