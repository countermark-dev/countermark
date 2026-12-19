## Countermark: SalesAgent

_Sample data from `countermark demo`._

**Score 81 / 100**. 133 pass, 24 fail, 7 unclear.

| Why it failed | Tests |
|---|---:|
| Wrong measure: Sales Amount used for revenue | 11 |
| Fiscal year read as calendar year | 6 |
| Filter value: "UK" vs "United Kingdom" | 4 |
| Missed a filter on Category | 1 |
| Double count: counted rows, not distinct values | 1 |
| Units: a count instead of a rate | 1 |

| Test | Question | Agent said | Right answer | Cause |
|---|---|---:|---:|---|
| t-0009 | What was revenue from locks in fiscal 2025? | $266,461.15 | $261,651.22 | wrong measure |
| t-0016 | What was revenue in Canada in calendar year 2025? | $1,195,141.43 | $1,171,219.55 | wrong measure |
| t-0032 | What was revenue in Australia in calendar year 2025? | $891,417.86 | $873,827.79 | wrong measure |
| t-0036 | What was revenue for Bikes in calendar year 2026? | $7,055,183.40 | $6,926,829.90 | wrong measure |
| t-0041 | What was revenue for Helmets in calendar year 2024? | $498,137.92 | $488,837.10 | wrong measure |
| t-0042 | What was revenue for Clothing in calendar year 2024? | $706,835.88 | $693,429.12 | wrong measure |
| t-0044 | What was revenue for Clothing in calendar year 2025? | $809,094.69 | $794,330.88 | wrong measure |
| t-0049 | What was revenue for Bikes in calendar year 2024? | $5.45M | $5,355,090.31 | wrong measure |
| t-0052 | What was revenue in Germany in calendar year 2024? | $888,027.28 | $871,245.63 | wrong measure |
| t-0058 | What was revenue for Clothing in calendar year 2026? | $967,913.44 | $949,422.51 | wrong measure |
| t-0069 | What was revenue in Germany in calendar year 2026? | $1,190,956.07 | $1,168,836.14 | wrong measure |
| t-0085 | What was the average order value in Q1 of fiscal 2025? | $542.38 | $681.23 | fiscal vs calendar year |
| t-0086 | How many units did we sell in Q1 of fiscal 2024? | 7,989 | 6,859 | fiscal vs calendar year |
| t-0087 | What was revenue in Q4 of fiscal 2024? | $1,811,835.49 | $1,463,718.86 | fiscal vs calendar year |
| t-0088 | What was the returns rate in Q4 of fiscal 2025? | 2.4% | 2.631% | fiscal vs calendar year |
| t-0089 | What was the gross margin in Q1 of fiscal 2025? | 33.9% | 35.1109% | fiscal vs calendar year |
| t-0090 | What was the average order value in Q4 of fiscal 2024? | $566.02 | $555.70 | fiscal vs calendar year |
| t-0014 | What was the gross margin in the United Kingdom in calendar year 2025? | 0.0% | 39.1662% | filter value |
| t-0029 | What was the returns rate in the United Kingdom in calendar year 2024? | 0.0% | 2.5246% | filter value |
| t-0034 | How many orders were there in the United Kingdom in calendar year 2024? | 0 | 2,148 | filter value |
| t-0057 | What was revenue in the United Kingdom in calendar year 2026? | $0.00 | $1,779,221.78 | filter value |
| t-0002 | How many units of helmets did we sell in 2026? | 45,341 | 8,009 | missed filter |
| t-0005 | How many customers bought gloves in 2025? | 4,044 | 2,995 | double count |
| t-0006 | What was the returns rate for clothing in 2026? | 387 | 4.155% | units |

Kept out of the score: 12 grade C tests, 1 source conflict.

<sub>Run 20270203-090000-demo-full. Config sha256 cccccccccccc, tests sha256 777777777777, data fingerprints for 3 tables. Check them with countermark verify.</sub>

<sub>Tested with [Countermark](https://countermark.sh)</sub>
