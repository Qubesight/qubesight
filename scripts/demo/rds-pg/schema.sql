-- QubeSight sensitive-data discovery test schema (AWS RDS / Aurora PostgreSQL, also plain PostgreSQL 13+).
--
-- Run as the RDS master user (or any role with CREATEDB), connected to the default database:
--   psql "host=<endpoint> port=5432 dbname=postgres user=<master> sslmode=verify-full sslrootcert=global-bundle.pem" -f schema.sql
-- then seed.sql and roles.sql (see the header of each). Re-running drops and recreates the two application schemas.
--
-- Layout: database appdb, schema public (customers, health, HR, decoys) and schema billing (cards, payments, invoices, ledger).
-- Every column is listed in truth.csv with the expected classification. All data is FAKE (seed.sql).

SELECT 'CREATE DATABASE appdb' WHERE NOT EXISTS (SELECT 1 FROM pg_database WHERE datname = 'appdb') \gexec
\connect appdb

SET client_min_messages = warning;
DROP SCHEMA IF EXISTS billing CASCADE;
DROP SCHEMA IF EXISTS scratch CASCADE;
DROP TABLE IF EXISTS public.prescriptions, public.medical_records, public.patients, public.payroll, public.employees,
	public.orders, public.products, public.loyalty_programs, public.customers CASCADE;
RESET client_min_messages;

-- Before PostgreSQL 15 every role may create objects in public; the scan user must not.
REVOKE CREATE ON SCHEMA public FROM PUBLIC;

CREATE SCHEMA billing;
-- scratch: the workload's own playground (CREATE/DROP TABLE, GRANT/REVOKE); owned by qs_app in roles.sql.
CREATE SCHEMA scratch;

-- ---------------------------------------------------------------- customers (PII)
CREATE TABLE public.customers (
	customer_id        integer PRIMARY KEY,
	full_name          text NOT NULL,
	email              text NOT NULL,
	phone              text,              -- E.164
	ssn                text,              -- US SSN NNN-NN-NNNN
	date_of_birth      date,
	address_line       text,
	city               text,
	postal_code        text,
	country_code       char(2),           -- decoy
	email_verified     boolean NOT NULL DEFAULT false,  -- decoy (flag)
	contact_preference text,              -- decoy: email / sms / phone
	loyalty_tier       text,              -- decoy
	created_at         timestamptz NOT NULL DEFAULT now()  -- decoy
);

-- ---------------------------------------------------------------- catalogue / orders (decoys)
CREATE TABLE public.products (
	product_id   integer PRIMARY KEY,
	sku          text NOT NULL UNIQUE,
	product_name text NOT NULL,
	category     text NOT NULL,
	phone_model  text,                    -- decoy: device model of a phone case
	unit_price   numeric(10,2) NOT NULL,
	stock_qty    integer NOT NULL,
	created_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE public.orders (
	order_id        bigserial PRIMARY KEY,
	customer_id     integer NOT NULL REFERENCES public.customers,  -- decoy (numeric FK)
	order_status    text NOT NULL,
	total_amount    numeric(12,2) NOT NULL,
	currency_code   char(3) NOT NULL,
	country_code    char(2) NOT NULL,
	shipping_method text NOT NULL,
	created_at      timestamptz NOT NULL DEFAULT now(),
	updated_at      timestamptz
);

CREATE TABLE public.loyalty_programs (
	program_id    integer PRIMARY KEY,
	store_code    text NOT NULL,
	region        text NOT NULL,
	card_count    integer NOT NULL,       -- decoy: number of loyalty cards issued
	email_enabled boolean NOT NULL,       -- decoy (flag)
	sms_enabled   boolean NOT NULL,       -- decoy (flag)
	starts_on     date NOT NULL
);

-- ---------------------------------------------------------------- health (PHI / HIPAA)
CREATE TABLE public.patients (
	patient_id          integer PRIMARY KEY,
	mrn                 text NOT NULL UNIQUE,   -- medical record number
	first_name          text NOT NULL,
	last_name           text NOT NULL,
	date_of_birth       date NOT NULL,
	gender              text,
	phone               text,
	insurance_member_id text,
	blood_type          text,
	created_at          timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE public.medical_records (
	record_id      bigint PRIMARY KEY,
	patient_id     integer NOT NULL REFERENCES public.patients,
	visit_date     date NOT NULL,
	diagnosis_code text NOT NULL,          -- ICD-10
	diagnosis_desc text,
	attending_physician text,
	notes          text
);

CREATE TABLE public.prescriptions (
	rx_id         bigint PRIMARY KEY,
	patient_id    integer NOT NULL REFERENCES public.patients,
	atc_code      text NOT NULL,           -- WHO ATC drug code
	drug_name     text NOT NULL,
	dosage        text NOT NULL,
	prescribed_on date NOT NULL,
	refills       smallint NOT NULL DEFAULT 0
);

-- ---------------------------------------------------------------- HR (PII + FIN)
CREATE TABLE public.employees (
	employee_id integer PRIMARY KEY,
	first_name  text NOT NULL,
	last_name   text NOT NULL,
	work_email  text NOT NULL,
	phone       text,                      -- (NNN) NNN-NNNN
	national_id text,                      -- SSN format
	department  text NOT NULL,             -- decoy
	job_title   text NOT NULL,             -- decoy
	hire_date   date NOT NULL              -- decoy
);

CREATE TABLE public.payroll (
	payroll_id          bigint PRIMARY KEY,
	employee_id         integer NOT NULL REFERENCES public.employees,
	pay_period          text NOT NULL,     -- decoy (YYYY-MM)
	gross_salary        numeric(12,2) NOT NULL,
	net_salary          numeric(12,2) NOT NULL,
	bank_iban           text NOT NULL,
	bank_account_number text NOT NULL,
	routing_number      text NOT NULL
);

-- ---------------------------------------------------------------- billing (PCI DSS + SOX), non-public schema
CREATE TABLE billing.cards (
	card_id         integer PRIMARY KEY,
	customer_id     integer NOT NULL REFERENCES public.customers,
	cardholder_name text NOT NULL,
	card_number     text NOT NULL,         -- PAN (Luhn-valid test numbers)
	card_expiry     text NOT NULL,         -- MM/YY
	cvv             text NOT NULL,         -- must never be stored: the worst PCI finding
	card_brand      text NOT NULL,         -- decoy
	card_last4      text NOT NULL,         -- decoy: truncated PAN is out of PCI scope
	is_default      boolean NOT NULL DEFAULT false
);

CREATE TABLE billing.invoices (
	invoice_id    integer PRIMARY KEY,
	invoice_no    text NOT NULL UNIQUE,    -- decoy
	customer_id   integer NOT NULL REFERENCES public.customers,
	billing_email text NOT NULL,
	amount_due    numeric(12,2) NOT NULL,
	due_date      date NOT NULL,
	status        text NOT NULL
);

CREATE TABLE billing.payments (
	payment_id bigserial PRIMARY KEY,
	invoice_id integer NOT NULL REFERENCES billing.invoices,
	card_id    integer REFERENCES billing.cards,  -- decoy (numeric FK)
	payer_iban text,                       -- SEPA direct debit
	amount     numeric(12,2) NOT NULL,
	currency   char(3) NOT NULL,
	status     text NOT NULL,
	auth_code  text,                       -- decoy: 6-char processor authorisation code
	paid_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE billing.general_ledger (
	gl_id        bigint PRIMARY KEY,
	account_code text NOT NULL,
	account_name text NOT NULL,
	fiscal_period text NOT NULL,
	debit        numeric(14,2) NOT NULL DEFAULT 0,
	credit       numeric(14,2) NOT NULL DEFAULT 0,
	balance      numeric(14,2) NOT NULL
);

CREATE TABLE billing.journal_entries (
	entry_id     bigint PRIMARY KEY,
	entry_date   date NOT NULL,
	account_code text NOT NULL,
	description  text NOT NULL,
	amount       numeric(14,2) NOT NULL,
	posted_by    text NOT NULL,
	approved_by  text
);
