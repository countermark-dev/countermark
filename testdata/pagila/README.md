# Discovery on Pagila

A discovery run on a real PostgreSQL 17 database, which anyone can repeat.
The workflow `.github/workflows/discovery-pagila.yml` runs it by hand:

```sh
gh workflow run discovery-pagila.yml
```

## What it sets up

- **Pagila 3.1.0**, the PostgreSQL port of the Sakila sample database, from
  <https://github.com/devrimgunduz/pagila> at commit `fef9675`, checked
  against its SHA-256 sums. It's under the MIT licence. Later releases need
  PostgreSQL 18 and pgvector.
- **Three views** in `views.sql`, each with a business rule:
  - `reporting.active_customers` leaves out cancelled accounts (`active = 1`).
  - `reporting.monthly_returns` counts rentals by `return_date` instead of
    `rental_date`.
  - `reporting.revenue_open_accounts` sums payments through a join to
    `customer`, filtered on the joined table.
- **66 analyst queries** in `queries.sql`, run as the `analyst` role so
  `pg_stat_statements` has history. Most count rentals by `rental_date`; three
  count them by `return_date`, the less used definition.
- **Two roles**: `analyst`, and `countermark_reader`, which can read the
  tables, views and query history (`pg_read_all_stats`) and nothing else.

## What the workflow does

1. `countermark init --engine postgres --data 127.0.0.1/pagila --auth password`,
   which runs discovery and adds what it found to `countermark.yaml`.
2. `countermark gen`.
3. `countermark run` against `agent/`, a stand-in HTTP agent. It answers
   from the tests file the way the sample agent in `countermark demo` does:
   most answers right, some wrong, a few with no number, and every other
   question that has another definition answered by that definition. It
   never connects to the database.
4. `countermark verify` on the JSON report.

Everything is uploaded as the `pagila-discovery` artifact: the discovery
proposals with their evidence (`discover.json`), `countermark.yaml`, the
tests file, the report in every format, and the output of each step.

## On your own machine

```sh
docker run -d --name pagila -p 5432:5432 -e POSTGRES_PASSWORD=change-me \
  postgres:17 -c shared_preload_libraries=pg_stat_statements
PGHOST=127.0.0.1 PGPASSWORD=change-me READER_PASSWORD=reader-pw ANALYST_PASSWORD=analyst-pw \
  bash testdata/pagila/setup.sh
```

Then follow the steps in the workflow, with `PGUSER=countermark_reader` and
`PGPASSWORD=reader-pw`. Remove the container with `docker rm -f pagila`.
