## Countermark: HTTP agent

**Score 88 / 100**. 22 pass, 3 fail, 0 unclear.

| Why it failed | Tests |
|---|---:|
| Cause unknown: the agent didn't share its query | 18 |

| Test | Question | Agent said | Right answer | Cause |
|---|---|---:|---:|---|
| t-0003 | What was the Sales Price in Spain in 2011? | 13621.96 | 12,382.69 | unknown |
| t-0011 | What was the Sales Quantity for Completed in 2011? | 5828533.60 | 5,298,666.00 | unknown |
| t-0019 | What was the Sales Price for Cancelled in 2010? | 522905.90 | 475,368.09 | unknown |
| t-0027 | What was the Sales Price in France in 2011? | 45642.89 | 41,492.63 | unknown |
| t-0035 | What was the Sales Quantity in Spain in 2010? | 17516.30 | 15,923.00 | unknown |
| t-0043 | What was the Sales Quantity in Spain in 2011? | 28553.70 | 25,957.00 | unknown |
| t-0051 | What were number of Sales for Cancelled in 2011? | 9417.00 | 8,560.00 | unknown |
| t-0059 | What was the Sales Price in 2011? | 2462132.24 | 2,238,301.12 | unknown |
| t-0075 | What was the Sales Quantity last month? | 1.00 | 0.00 | unknown |
| t-0083 | What were net sales for Completed in 2011? | 10802916.51 | 9,820,832.28 | unknown |
| t-0091 | What were net sales for Cancelled in 2010? | 1.00 | 0.00 | unknown |
| t-0099 | What were net sales last quarter? | 1.00 | 0.00 | unknown |
| t-0107 | What was the SalesRaw Price in Germany in 2010? | 33610.76 | 30,554.33 | unknown |
| t-0115 | What was the SalesRaw Price in EIRE in 2010? | 81839.13 | 74,398.30 | unknown |
| t-0123 | What was the SalesRaw Price in the United Kingdom in 2010? | 2499350.21 | 2,272,135.64 | unknown |
| t-0131 | How many SalesRaw were there in Spain in 2010? | 1228.60 | 1,116 | unknown |
| t-0139 | How many SalesRaw Quantity did we have in 2011? | 5317646.30 | 4,834,223 | unknown |
| t-0155 | What was the SalesRaw Price last month? | 1.00 | 0.00 | unknown |

Kept out of the score: 132 grade C tests.

<sub>Run 20261221-112649.711. Config sha256 4c8023f159e7, tests sha256 0a87725c8ee8, data fingerprints for 2 tables. Check them with countermark verify.</sub>

<sub>Tested with [Countermark](https://countermark.sh)</sub>
