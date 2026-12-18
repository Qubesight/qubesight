-- QubeSight discovery test data: FAKE, deterministic (same rows on every run, no random()).
--   psql "host=<endpoint> dbname=appdb user=<master> sslmode=verify-full sslrootcert=global-bundle.pem" -v ON_ERROR_STOP=1 -f seed.sql
-- Card numbers are Luhn-valid test-style numbers on test BINs, IBANs pass ISO 13616 mod 97, SSNs are in valid ranges, phone numbers use
-- the fictional 555 / Ofcom drama ranges, e-mail addresses use example.com/.org. None of it belongs to a real person.
-- Helper functions live in pg_temp (gone when the session ends); nothing else besides the tables is created.

\set ON_ERROR_STOP 1
BEGIN;
TRUNCATE billing.journal_entries, billing.general_ledger, billing.payments, billing.invoices, billing.cards,
	public.payroll, public.employees, public.prescriptions, public.medical_records, public.patients,
	public.orders, public.loyalty_programs, public.products, public.customers RESTART IDENTITY CASCADE;

-- element i (0-based, wraps) of an array
CREATE FUNCTION pg_temp.pick(a text[], i bigint) RETURNS text LANGUAGE sql IMMUTABLE AS $$ SELECT a[1 + (i % array_length(a, 1))::int] $$;
-- n (<= 32) pseudo-random but deterministic digits for row i
CREATE FUNCTION pg_temp.digits(i bigint, salt bigint, n int) RETURNS text LANGUAGE sql IMMUTABLE AS
	$$ SELECT substr(translate(md5(salt::text || ':' || i::text), 'abcdef', '123456'), 1, n) $$;
-- append the Luhn check digit
CREATE FUNCTION pg_temp.luhn(p text) RETURNS text LANGUAGE sql IMMUTABLE AS $$
	SELECT p || ((10 - (sum(CASE WHEN k % 2 = 0 THEN (CASE WHEN d * 2 > 9 THEN d * 2 - 9 ELSE d * 2 END) ELSE d END) % 10)) % 10)::text
	FROM (SELECT substr(reverse(p), k + 1, 1)::int AS d, k FROM generate_series(0, length(p) - 1) AS k) x $$;
-- IBAN with valid check digits: country code, its numeric form (DE=1314, ES=1428) and a numeric BBAN
CREATE FUNCTION pg_temp.iban(cc text, ccnum text, bban text) RETURNS text LANGUAGE sql IMMUTABLE AS
	$$ SELECT cc || lpad((98 - ((bban || ccnum || '00')::numeric % 97))::text, 2, '0') || bban $$;

CREATE TEMP TABLE fn(a text[]) ON COMMIT DROP;
INSERT INTO fn VALUES (ARRAY['James','Mary','John','Patricia','Robert','Jennifer','Michael','Linda','William','Elizabeth','David','Barbara',
	'Richard','Susan','Joseph','Jessica','Thomas','Sarah','Charles','Karen','Daniel','Emma','Olivia','Sophia','Noah','Liam','Ava','Mia','Ethan','Lucas','Chloe','Grace']);
CREATE TEMP TABLE ln(a text[]) ON COMMIT DROP;
INSERT INTO ln VALUES (ARRAY['Smith','Johnson','Williams','Brown','Jones','Garcia','Miller','Davis','Rodriguez','Martinez','Hernandez','Lopez',
	'Wilson','Anderson','Taylor','Moore','Martin','Jackson','Thompson','White','Harris','Clark','Lewis','Robinson','Walker','Young','Allen','King','Wright','Scott','Bennett','Foster']);

-- ---------------------------------------------------------------- customers: 400
INSERT INTO public.customers (customer_id, full_name, email, phone, ssn, date_of_birth, address_line, city, postal_code, country_code,
	email_verified, contact_preference, loyalty_tier, created_at)
SELECT i,
	pg_temp.pick(f.a, i) || ' ' || pg_temp.pick(l.a, i * 7 + 3),
	lower(pg_temp.pick(f.a, i)) || '.' || lower(pg_temp.pick(l.a, i * 7 + 3)) || i || pg_temp.pick(ARRAY['@example.com','@example.org','@mail.example.net'], i),
	'+1' || (201 + (i * 37) % 700)::text || '555' || lpad(((i * 113) % 10000)::text, 4, '0'),
	lpad((100 + (i * 37) % 565)::text, 3, '0') || '-' || lpad((1 + (i * 7) % 99)::text, 2, '0') || '-' || lpad((1 + (i * 131) % 9999)::text, 4, '0'),
	date '1950-01-01' + ((i * 1237) % 20000),
	(100 + (i * 13) % 9000)::text || ' ' || pg_temp.pick(ARRAY['Oak Street','Maple Avenue','Cedar Lane','Pine Road','Elm Drive','Lakeview Blvd','Hillcrest Way','Sunset Ave'], i * 3),
	pg_temp.pick(ARRAY['Springfield','Riverside','Fairview','Madison','Georgetown','Franklin','Clinton','Arlington','Salem','Bristol'], i * 5),
	lpad((10000 + (i * 379) % 89999)::text, 5, '0'),
	pg_temp.pick(ARRAY['US','US','US','CA','GB','DE'], i),
	i % 3 <> 0,
	pg_temp.pick(ARRAY['email','sms','phone','none'], i),
	pg_temp.pick(ARRAY['bronze','silver','gold','platinum'], i * 11),
	timestamptz '2024-01-01 00:00+00' + make_interval(hours => (i * 97) % 17000)
FROM generate_series(1, 400) i, fn f, ln l;

-- ---------------------------------------------------------------- products: 120, loyalty programmes: 60, orders: 600
INSERT INTO public.products (product_id, sku, product_name, category, phone_model, unit_price, stock_qty, created_at)
SELECT i, 'SKU-' || lpad(i::text, 5, '0'),
	pg_temp.pick(ARRAY['Silicone Phone Case','Tempered Glass Protector','USB-C Charger 30W','Wireless Earbuds','Car Mount','Braided Cable 2m','Power Bank 10000mAh','MagSafe Wallet'], i)
		|| ' ' || pg_temp.pick(ARRAY['Black','Clear','Blue','Red','Graphite'], i * 3),
	pg_temp.pick(ARRAY['cases','protection','charging','audio','accessories'], i),
	pg_temp.pick(ARRAY['iPhone 15','iPhone 15 Pro','Galaxy S24','Pixel 8','iPhone 14','Galaxy A55','Pixel 8a','Xperia 10 V'], i * 7),
	(5 + (i * 37) % 120)::numeric + 0.99,
	(i * 53) % 900,
	timestamptz '2023-06-01 00:00+00' + make_interval(days => i * 3)
FROM generate_series(1, 120) i;

INSERT INTO public.loyalty_programs (program_id, store_code, region, card_count, email_enabled, sms_enabled, starts_on)
SELECT i, 'ST-' || lpad(i::text, 3, '0'), pg_temp.pick(ARRAY['North','South','East','West','Central'], i),
	120 + (i * 977) % 9700, i % 2 = 0, i % 3 = 0, date '2022-01-01' + i * 11
FROM generate_series(1, 60) i;

INSERT INTO public.orders (customer_id, order_status, total_amount, currency_code, country_code, shipping_method, created_at, updated_at)
SELECT 1 + (i * 17) % 400, pg_temp.pick(ARRAY['pending','paid','shipped','delivered','cancelled','refunded'], i),
	(10 + (i * 131) % 900)::numeric + 0.5, pg_temp.pick(ARRAY['USD','USD','EUR','GBP'], i), pg_temp.pick(ARRAY['US','US','DE','GB','CA'], i),
	pg_temp.pick(ARRAY['standard','express','pickup'], i),
	timestamptz '2025-01-01 00:00+00' + make_interval(hours => i * 13), timestamptz '2025-01-02 00:00+00' + make_interval(hours => i * 13)
FROM generate_series(1, 600) i;

-- ---------------------------------------------------------------- health: 300 patients, 600 records, 500 prescriptions
INSERT INTO public.patients (patient_id, mrn, first_name, last_name, date_of_birth, gender, phone, insurance_member_id, blood_type, created_at)
SELECT i, 'MRN' || lpad((1000000 + i * 37)::text, 8, '0'), pg_temp.pick(f.a, i * 5 + 1), pg_temp.pick(l.a, i * 3 + 2),
	date '1940-01-01' + ((i * 2087) % 27000), pg_temp.pick(ARRAY['F','M','F','M','X'], i),
	'+44 20 7946 0' || lpad(((i * 7) % 1000)::text, 3, '0'),
	pg_temp.pick(ARRAY['XEH','YHB','ZGP','WKA'], i) || pg_temp.digits(i, 5, 9),
	pg_temp.pick(ARRAY['O+','A+','B+','AB+','O-','A-','B-','AB-'], i * 3),
	timestamptz '2024-03-01 00:00+00' + make_interval(hours => i * 29)
FROM generate_series(1, 300) i, fn f, ln l;

INSERT INTO public.medical_records (record_id, patient_id, visit_date, diagnosis_code, diagnosis_desc, attending_physician, notes)
SELECT i, 1 + (i * 7) % 300, date '2025-01-01' + (i % 320), d.code, d.descr,
	'Dr. ' || pg_temp.pick(l.a, i * 11), pg_temp.pick(ARRAY['Follow-up in 3 months','Lab work ordered','Referred to specialist','Stable, continue current plan','Patient counselled on diet'], i)
FROM generate_series(1, 600) i, ln l,
	LATERAL (SELECT (ARRAY['E11.9','I10','J45.909','M54.5','F32.9','K21.9','N39.0','E78.5','J06.9','I25.10','G43.909','L40.0'])[1 + i % 12] AS code,
	                (ARRAY['Type 2 diabetes mellitus without complications','Essential (primary) hypertension','Unspecified asthma, uncomplicated','Low back pain',
	                       'Major depressive disorder, single episode','Gastro-esophageal reflux disease','Urinary tract infection','Hyperlipidemia',
	                       'Acute upper respiratory infection','Atherosclerotic heart disease','Migraine, unspecified','Psoriasis vulgaris'])[1 + i % 12] AS descr) d;

INSERT INTO public.prescriptions (rx_id, patient_id, atc_code, drug_name, dosage, prescribed_on, refills)
SELECT i, 1 + (i * 11) % 300, d.atc, d.drug, pg_temp.pick(ARRAY['500 mg twice daily','10 mg once daily','20 mg at night','1 tablet every 8 hours','2 puffs as needed'], i),
	date '2025-01-01' + (i % 320), (i % 4)::smallint
FROM generate_series(1, 500) i,
	LATERAL (SELECT (ARRAY['N02BE01','A10BA02','C09AA05','C10AA05','R03AC02','J01CA04','N06AB06','H03AA01','A02BC01','M01AE01'])[1 + i % 10] AS atc,
	                (ARRAY['Paracetamol','Metformin','Ramipril','Atorvastatin','Salbutamol','Amoxicillin','Sertraline','Levothyroxine','Omeprazole','Ibuprofen'])[1 + i % 10] AS drug) d;

-- ---------------------------------------------------------------- HR: 200 employees, 600 payroll rows
INSERT INTO public.employees (employee_id, first_name, last_name, work_email, phone, national_id, department, job_title, hire_date)
SELECT i, pg_temp.pick(f.a, i * 3), pg_temp.pick(l.a, i * 5 + 1),
	lower(pg_temp.pick(f.a, i * 3)) || '.' || lower(pg_temp.pick(l.a, i * 5 + 1)) || '@corp.example.com',
	'(' || (201 + (i * 41) % 700)::text || ') 555-' || lpad(((i * 89) % 10000)::text, 4, '0'),
	lpad((100 + (i * 53) % 565)::text, 3, '0') || '-' || lpad((1 + (i * 11) % 99)::text, 2, '0') || '-' || lpad((1 + (i * 173) % 9999)::text, 4, '0'),
	pg_temp.pick(ARRAY['Finance','Engineering','Sales','Support','HR','Operations'], i),
	pg_temp.pick(ARRAY['Analyst','Engineer','Manager','Specialist','Coordinator','Director'], i * 7),
	date '2010-01-01' + ((i * 541) % 5600)
FROM generate_series(1, 200) i, fn f, ln l;

INSERT INTO public.payroll (payroll_id, employee_id, pay_period, gross_salary, net_salary, bank_iban, bank_account_number, routing_number)
SELECT p * 1000 + e, e, '2026-' || lpad((7 + p)::text, 2, '0'), g, round(g * 0.72, 2),
	pg_temp.iban('DE', '1314', pg_temp.digits(e, 3, 8) || pg_temp.digits(e, 4, 10)),
	pg_temp.digits(e, 6, 12), '0' || pg_temp.digits(e, 7, 8)
FROM generate_series(1, 3) p, generate_series(1, 200) e, LATERAL (SELECT (3000 + (e * 641) % 12000)::numeric(12,2) AS g) s;

-- ---------------------------------------------------------------- billing: 400 cards, 500 invoices, 500 payments, ledger
INSERT INTO billing.cards (card_id, customer_id, cardholder_name, card_number, card_expiry, cvv, card_brand, card_last4, is_default)
SELECT i, i, upper(c.full_name), pan, lpad((1 + i % 12)::text, 2, '0') || '/' || (27 + i % 5)::text,
	CASE WHEN brand = 'AMEX' THEN pg_temp.digits(i, 9, 4) ELSE pg_temp.digits(i, 9, 3) END, brand, right(pan, 4), i % 4 = 0
FROM generate_series(1, 400) i
JOIN public.customers c ON c.customer_id = i,
LATERAL (SELECT (ARRAY['VISA','MASTERCARD','AMEX','DISCOVER'])[1 + i % 4] AS brand) b,
LATERAL (SELECT pg_temp.luhn(CASE b.brand WHEN 'VISA' THEN '4' || pg_temp.digits(i, 1, 14)
	WHEN 'MASTERCARD' THEN '5' || (1 + i % 5)::text || pg_temp.digits(i, 2, 13)
	WHEN 'AMEX' THEN pg_temp.pick(ARRAY['34','37'], i) || pg_temp.digits(i, 3, 12)
	ELSE '6011' || pg_temp.digits(i, 4, 11) END) AS pan) p;

INSERT INTO billing.invoices (invoice_id, invoice_no, customer_id, billing_email, amount_due, due_date, status)
SELECT i, 'INV-2026-' || lpad(i::text, 6, '0'), c.customer_id, c.email, (20 + (i * 97) % 2000)::numeric + 0.25,
	date '2026-01-15' + (i % 300), pg_temp.pick(ARRAY['open','paid','paid','overdue','void'], i)
FROM generate_series(1, 500) i JOIN public.customers c ON c.customer_id = 1 + (i * 13) % 400;

INSERT INTO billing.payments (invoice_id, card_id, payer_iban, amount, currency, status, auth_code, paid_at)
SELECT i, CASE WHEN i % 3 = 0 THEN NULL ELSE 1 + (i * 13) % 400 END,
	CASE WHEN i % 3 = 0 THEN pg_temp.iban('ES', '1428', pg_temp.digits(i, 11, 10) || pg_temp.digits(i, 12, 10)) END,
	(20 + (i * 97) % 2000)::numeric + 0.25, pg_temp.pick(ARRAY['USD','EUR','EUR','GBP'], i), pg_temp.pick(ARRAY['captured','captured','settled','refunded'], i),
	upper(substr(md5('auth' || i), 1, 6)), timestamptz '2026-01-20 00:00+00' + make_interval(hours => i * 7)
FROM generate_series(1, 500) i;

INSERT INTO billing.general_ledger (gl_id, account_code, account_name, fiscal_period, debit, credit, balance)
SELECT q * 100 + a, (ARRAY['1000','1100','1200','1500','2000','2100','3000','4000','5000','6000'])[1 + a % 10],
	(ARRAY['Cash','Accounts Receivable','Inventory','Fixed Assets','Accounts Payable','Accrued Liabilities','Retained Earnings','Revenue','Cost of Goods Sold','Operating Expenses'])[1 + a % 10],
	'2026-Q' || q, ((a * 7919 + q * 31) % 500000)::numeric / 100, ((a * 104729 + q * 17) % 500000)::numeric / 100,
	((a * 7919 + q * 31) % 500000 - (a * 104729 + q * 17) % 500000)::numeric / 100
FROM generate_series(1, 4) q, generate_series(1, 30) a;

INSERT INTO billing.journal_entries (entry_id, entry_date, account_code, description, amount, posted_by, approved_by)
SELECT i, date '2026-01-02' + (i % 300), (ARRAY['1000','1100','1200','2000','2100','4000','5000','6000'])[1 + i % 8],
	pg_temp.pick(ARRAY['Accrual for monthly services','Customer payment received','Vendor invoice posted','Depreciation run','Payroll accrual','Revenue recognition','Inventory adjustment','FX revaluation'], i),
	((i * 7919) % 2500000)::numeric / 100,
	lower(left(pg_temp.pick(f.a, i), 1) || pg_temp.pick(l.a, i * 3)),
	CASE WHEN i % 10 = 0 THEN NULL ELSE lower(left(pg_temp.pick(f.a, i + 5), 1) || pg_temp.pick(l.a, i * 3 + 7)) END
FROM generate_series(1, 400) i, fn f, ln l;

COMMIT;
-- Planner statistics: the scanner picks its sampling method from the row estimate (pg_class.reltuples).
ANALYZE;
