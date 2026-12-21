## Countermark: HTTP agent

**Score 89 / 100**. 124 pass, 15 fail, 0 unclear.

From query history: 25 tests, based on 37 queries from history.

| Why it failed | Tests |
|---|---:|
| Cause unknown: the agent didn't share its query | 22 |

| Test | Question | Agent said | Right answer | Cause |
|---|---|---:|---:|---|
| t-0003 | What were net sales in January 2010? (from query history) | 717980.35 | 652,708.50 | unknown |
| t-0011 | How many cancelled lines did we have in Q1 2011? (from query history) | 2063.50 | 1,875 | unknown |
| t-0027 | What were net sales for Cancelled in 2011? | 1.00 | 0.00 | unknown |
| t-0035 | What were net sales in the USA in 2011? | 3939.43 | 3,580.39 | unknown |
| t-0043 | How many cancelled lines were there in EIRE in 2010? | 244.10 | 221 | unknown |
| t-0051 | How many customers were there in Germany in 2010? | 76.90 | 69 | unknown |
| t-0059 | What were net sales in EIRE in 2010? | 408003.47 | 370,911.34 | unknown |
| t-0067 | How many invoices were there for Cancelled in 2010? | 1.00 | 0 | unknown |
| t-0075 | How many units were there in France in 2010? | 180933.40 | 164,484 | unknown |
| t-0083 | What were net sales in the United Kingdom in 2010? | 9577871.96 | 8,707,155.42 | unknown |
| t-0091 | How many customers were there in EIRE in 2011? | 4.30 | 3 | unknown |
| t-0099 | By what percent did the number of customers change from 2010 to 2011? | 1.00 | -0.3071% | unknown |
| t-0115 | How many invoices did we have last quarter? | 1.00 | 0 | unknown |
| t-0123 | What was the Sales Price in EIRE in 2010? | 81839.13 | 74,398.30 | unknown |
| t-0131 | What was the Sales Price in Germany in 2011? | 39033.76 | 35,484.33 | unknown |
| t-0147 | How many count were there in Spain in 2010? | 1228.60 | 1,116 | unknown |
| t-0155 | How many count did we have in 2010? | 574986.40 | 522,714 | unknown |
| t-0163 | What was the SalesRaw Price in EIRE in 2010? | 81839.13 | 74,398.30 | unknown |
| t-0171 | What was the SalesRaw Price in Spain in 2011? | 13621.96 | 12,382.69 | unknown |
| t-0179 | How many Quantity were there in the Netherlands in 2010? | 195594.20 | 177,812 | unknown |
| t-0187 | How many Quantity did we have in 2010? | 5889600.10 | 5,354,181 | unknown |
| t-0195 | What was the SalesRaw Price last quarter? | 1.00 | 0.00 | unknown |

Kept out of the score: 59 grade C tests.

<sub>Run 20261221-060932.141. Config sha256 9187ddc0980a, tests sha256 611ae0ea5702, data fingerprints for 2 tables. Check them with countermark verify.</sub>

<sub>Tested with [Countermark](https://countermark.sh)</sub>
