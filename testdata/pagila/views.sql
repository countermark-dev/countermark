-- Three views a reporting team might write on Pagila, each with a business
-- rule in it. Discovery reads these definitions as evidence.
CREATE SCHEMA reporting;

-- Customers, leaving out closed accounts. In Pagila, active = 0 marks a
-- customer who cancelled.
CREATE VIEW reporting.active_customers AS
SELECT store_id, COUNT(*) AS customers
FROM public.customer
WHERE active = 1
GROUP BY store_id;

-- Rentals counted by the day the film came back (return_date), not the day
-- it was rented (rental_date), for the returns desk.
CREATE VIEW reporting.monthly_returns AS
SELECT date_trunc('month', return_date) AS month, COUNT(*) AS rentals
FROM public.rental
WHERE return_date >= DATE '2022-01-01'
GROUP BY date_trunc('month', return_date);

-- Revenue from customers whose accounts are open: a join to customer,
-- filtered on the joined table.
CREATE VIEW reporting.revenue_open_accounts AS
SELECT p.staff_id, SUM(p.amount) AS revenue
FROM public.payment p
JOIN public.customer c ON c.customer_id = p.customer_id
WHERE c.active = 1
GROUP BY p.staff_id;
