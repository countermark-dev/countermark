-- Queries an analyst might run on Pagila, so pg_stat_statements has
-- history for discovery to read. setup.sh runs them as the analyst role.
-- 66 queries. pg_stat_statements groups each shape with its dates replaced,
-- so a shape run for several months counts as one query run several times.

-- Rentals by the day they were rented. The team's usual definition.
SELECT COUNT(*) AS rentals FROM rental WHERE rental_date >= '2022-05-01' AND rental_date < '2022-06-01';
SELECT COUNT(*) AS rentals FROM rental WHERE rental_date >= '2022-06-01' AND rental_date < '2022-07-01';
SELECT COUNT(*) AS rentals FROM rental WHERE rental_date >= '2022-07-01' AND rental_date < '2022-08-01';
SELECT COUNT(*) AS rentals FROM rental WHERE rental_date >= '2022-08-01' AND rental_date < '2022-09-01';
SELECT staff_id, COUNT(*) AS rentals FROM rental WHERE rental_date >= '2022-06-01' AND rental_date < '2022-07-01' GROUP BY staff_id;
SELECT staff_id, COUNT(*) AS rentals FROM rental WHERE rental_date >= '2022-07-01' AND rental_date < '2022-08-01' GROUP BY staff_id;
SELECT staff_id, COUNT(*) AS rentals FROM rental WHERE rental_date >= '2022-08-01' AND rental_date < '2022-09-01' GROUP BY staff_id;
SELECT i.store_id, COUNT(*) AS rentals FROM rental r JOIN inventory i ON i.inventory_id = r.inventory_id WHERE r.rental_date >= '2022-06-01' AND r.rental_date < '2022-07-01' GROUP BY i.store_id;
SELECT i.store_id, COUNT(*) AS rentals FROM rental r JOIN inventory i ON i.inventory_id = r.inventory_id WHERE r.rental_date >= '2022-07-01' AND r.rental_date < '2022-08-01' GROUP BY i.store_id;
SELECT i.store_id, COUNT(*) AS rentals FROM rental r JOIN inventory i ON i.inventory_id = r.inventory_id WHERE r.rental_date >= '2022-08-01' AND r.rental_date < '2022-09-01' GROUP BY i.store_id;
SELECT f.rating, COUNT(*) AS rentals FROM rental r JOIN inventory i ON i.inventory_id = r.inventory_id JOIN film f ON f.film_id = i.film_id WHERE r.rental_date >= '2022-07-01' AND r.rental_date < '2022-08-01' GROUP BY f.rating ORDER BY rentals DESC;
SELECT f.rating, COUNT(*) AS rentals FROM rental r JOIN inventory i ON i.inventory_id = r.inventory_id JOIN film f ON f.film_id = i.film_id WHERE r.rental_date >= '2022-08-01' AND r.rental_date < '2022-09-01' GROUP BY f.rating ORDER BY rentals DESC;
SELECT customer_id, COUNT(*) AS rentals FROM rental WHERE rental_date >= '2022-07-01' AND rental_date < '2022-08-01' GROUP BY customer_id ORDER BY rentals DESC LIMIT 10;
SELECT customer_id, COUNT(*) AS rentals FROM rental WHERE rental_date >= '2022-08-01' AND rental_date < '2022-09-01' GROUP BY customer_id ORDER BY rentals DESC LIMIT 10;
SELECT date_trunc('month', rental_date) AS month, COUNT(*) AS rentals FROM rental WHERE rental_date >= '2022-05-01' GROUP BY date_trunc('month', rental_date) ORDER BY month;
SELECT date_trunc('month', rental_date) AS month, COUNT(*) AS rentals FROM rental WHERE rental_date >= '2022-02-01' GROUP BY date_trunc('month', rental_date) ORDER BY month;
SELECT ci.city, COUNT(*) AS rentals FROM rental r JOIN customer c ON c.customer_id = r.customer_id JOIN address a ON a.address_id = c.address_id JOIN city ci ON ci.city_id = a.city_id WHERE r.rental_date >= '2022-07-01' AND r.rental_date < '2022-08-01' GROUP BY ci.city ORDER BY rentals DESC LIMIT 10;
SELECT ci.city, COUNT(*) AS rentals FROM rental r JOIN customer c ON c.customer_id = r.customer_id JOIN address a ON a.address_id = c.address_id JOIN city ci ON ci.city_id = a.city_id WHERE r.rental_date >= '2022-08-01' AND r.rental_date < '2022-09-01' GROUP BY ci.city ORDER BY rentals DESC LIMIT 10;
SELECT cat.name, COUNT(*) AS rentals FROM rental r JOIN inventory i ON i.inventory_id = r.inventory_id JOIN film_category fc ON fc.film_id = i.film_id JOIN category cat ON cat.category_id = fc.category_id WHERE r.rental_date >= '2022-07-01' AND r.rental_date < '2022-08-01' GROUP BY cat.name;

-- Rentals by the day they came back. Used less often, by the returns desk.
SELECT COUNT(*) AS rentals FROM rental WHERE return_date >= '2022-06-01' AND return_date < '2022-07-01';
SELECT COUNT(*) AS rentals FROM rental WHERE return_date >= '2022-07-01' AND return_date < '2022-08-01';
SELECT staff_id, COUNT(*) AS rentals FROM rental WHERE return_date >= '2022-07-01' AND return_date < '2022-08-01' GROUP BY staff_id;

-- Revenue by payment date.
SELECT SUM(amount) AS revenue FROM payment WHERE payment_date >= '2022-02-01' AND payment_date < '2022-03-01';
SELECT SUM(amount) AS revenue FROM payment WHERE payment_date >= '2022-03-01' AND payment_date < '2022-04-01';
SELECT SUM(amount) AS revenue FROM payment WHERE payment_date >= '2022-04-01' AND payment_date < '2022-05-01';
SELECT SUM(amount) AS revenue FROM payment WHERE payment_date >= '2022-05-01' AND payment_date < '2022-06-01';
SELECT SUM(amount) AS revenue FROM payment WHERE payment_date >= '2022-06-01' AND payment_date < '2022-07-01';
SELECT SUM(amount) AS revenue FROM payment WHERE payment_date >= '2022-07-01' AND payment_date < '2022-08-01';
SELECT staff_id, SUM(amount) AS revenue FROM payment WHERE payment_date >= '2022-04-01' AND payment_date < '2022-05-01' GROUP BY staff_id;
SELECT staff_id, SUM(amount) AS revenue FROM payment WHERE payment_date >= '2022-05-01' AND payment_date < '2022-06-01' GROUP BY staff_id;
SELECT staff_id, SUM(amount) AS revenue FROM payment WHERE payment_date >= '2022-06-01' AND payment_date < '2022-07-01' GROUP BY staff_id;
SELECT staff_id, SUM(amount) AS revenue FROM payment WHERE payment_date >= '2022-07-01' AND payment_date < '2022-08-01' GROUP BY staff_id;
SELECT s.store_id, SUM(p.amount) AS revenue FROM payment p JOIN staff s ON s.staff_id = p.staff_id WHERE p.payment_date >= '2022-05-01' AND p.payment_date < '2022-06-01' GROUP BY s.store_id;
SELECT s.store_id, SUM(p.amount) AS revenue FROM payment p JOIN staff s ON s.staff_id = p.staff_id WHERE p.payment_date >= '2022-06-01' AND p.payment_date < '2022-07-01' GROUP BY s.store_id;
SELECT s.store_id, SUM(p.amount) AS revenue FROM payment p JOIN staff s ON s.staff_id = p.staff_id WHERE p.payment_date >= '2022-07-01' AND p.payment_date < '2022-08-01' GROUP BY s.store_id;
SELECT customer_id, SUM(amount) AS revenue FROM payment WHERE payment_date >= '2022-06-01' AND payment_date < '2022-07-01' GROUP BY customer_id ORDER BY revenue DESC LIMIT 10;
SELECT customer_id, SUM(amount) AS revenue FROM payment WHERE payment_date >= '2022-07-01' AND payment_date < '2022-08-01' GROUP BY customer_id ORDER BY revenue DESC LIMIT 10;
SELECT date_trunc('month', payment_date) AS month, SUM(amount) AS revenue FROM payment WHERE payment_date >= '2022-01-01' GROUP BY date_trunc('month', payment_date) ORDER BY month;
SELECT date_trunc('month', payment_date) AS month, SUM(amount) AS revenue FROM payment WHERE payment_date >= '2022-04-01' GROUP BY date_trunc('month', payment_date) ORDER BY month;
SELECT f.rating, SUM(p.amount) AS revenue FROM payment p JOIN rental r ON r.rental_id = p.rental_id JOIN inventory i ON i.inventory_id = r.inventory_id JOIN film f ON f.film_id = i.film_id WHERE p.payment_date >= '2022-06-01' AND p.payment_date < '2022-07-01' GROUP BY f.rating;
SELECT f.rating, SUM(p.amount) AS revenue FROM payment p JOIN rental r ON r.rental_id = p.rental_id JOIN inventory i ON i.inventory_id = r.inventory_id JOIN film f ON f.film_id = i.film_id WHERE p.payment_date >= '2022-07-01' AND p.payment_date < '2022-08-01' GROUP BY f.rating;
SELECT co.country, SUM(p.amount) AS revenue FROM payment p JOIN customer c ON c.customer_id = p.customer_id JOIN address a ON a.address_id = c.address_id JOIN city ci ON ci.city_id = a.city_id JOIN country co ON co.country_id = ci.country_id WHERE p.payment_date >= '2022-06-01' AND p.payment_date < '2022-07-01' GROUP BY co.country ORDER BY revenue DESC LIMIT 10;
SELECT SUM(p.amount) AS revenue FROM payment p JOIN customer c ON c.customer_id = p.customer_id WHERE c.active = 1 AND p.payment_date >= '2022-06-01' AND p.payment_date < '2022-07-01';

-- Payments: how many, and the average.
SELECT COUNT(*) AS payments FROM payment WHERE payment_date >= '2022-06-01' AND payment_date < '2022-07-01';
SELECT COUNT(*) AS payments FROM payment WHERE payment_date >= '2022-07-01' AND payment_date < '2022-08-01';
SELECT AVG(amount) AS average_payment FROM payment WHERE payment_date >= '2022-06-01' AND payment_date < '2022-07-01';
SELECT AVG(amount) AS average_payment FROM payment WHERE payment_date >= '2022-07-01' AND payment_date < '2022-08-01';

-- The film catalogue.
SELECT rating, COUNT(*) AS films FROM film GROUP BY rating;
SELECT COUNT(*) AS films FROM film WHERE length > 120;
SELECT store_id, COUNT(*) AS copies FROM inventory GROUP BY store_id;

-- The same dashboards, refreshed the next morning.
SELECT COUNT(*) AS rentals FROM rental WHERE rental_date >= '2022-05-01' AND rental_date < '2022-06-01';
SELECT COUNT(*) AS rentals FROM rental WHERE rental_date >= '2022-06-01' AND rental_date < '2022-07-01';
SELECT COUNT(*) AS rentals FROM rental WHERE rental_date >= '2022-07-01' AND rental_date < '2022-08-01';
SELECT COUNT(*) AS rentals FROM rental WHERE rental_date >= '2022-08-01' AND rental_date < '2022-09-01';
SELECT staff_id, COUNT(*) AS rentals FROM rental WHERE rental_date >= '2022-06-01' AND rental_date < '2022-07-01' GROUP BY staff_id;
SELECT staff_id, COUNT(*) AS rentals FROM rental WHERE rental_date >= '2022-07-01' AND rental_date < '2022-08-01' GROUP BY staff_id;
SELECT staff_id, COUNT(*) AS rentals FROM rental WHERE rental_date >= '2022-08-01' AND rental_date < '2022-09-01' GROUP BY staff_id;
SELECT i.store_id, COUNT(*) AS rentals FROM rental r JOIN inventory i ON i.inventory_id = r.inventory_id WHERE r.rental_date >= '2022-06-01' AND r.rental_date < '2022-07-01' GROUP BY i.store_id;
SELECT i.store_id, COUNT(*) AS rentals FROM rental r JOIN inventory i ON i.inventory_id = r.inventory_id WHERE r.rental_date >= '2022-07-01' AND r.rental_date < '2022-08-01' GROUP BY i.store_id;
SELECT i.store_id, COUNT(*) AS rentals FROM rental r JOIN inventory i ON i.inventory_id = r.inventory_id WHERE r.rental_date >= '2022-08-01' AND r.rental_date < '2022-09-01' GROUP BY i.store_id;
SELECT SUM(amount) AS revenue FROM payment WHERE payment_date >= '2022-02-01' AND payment_date < '2022-03-01';
SELECT SUM(amount) AS revenue FROM payment WHERE payment_date >= '2022-03-01' AND payment_date < '2022-04-01';
SELECT SUM(amount) AS revenue FROM payment WHERE payment_date >= '2022-04-01' AND payment_date < '2022-05-01';
SELECT SUM(amount) AS revenue FROM payment WHERE payment_date >= '2022-05-01' AND payment_date < '2022-06-01';
SELECT SUM(amount) AS revenue FROM payment WHERE payment_date >= '2022-06-01' AND payment_date < '2022-07-01';
SELECT SUM(amount) AS revenue FROM payment WHERE payment_date >= '2022-07-01' AND payment_date < '2022-08-01';
