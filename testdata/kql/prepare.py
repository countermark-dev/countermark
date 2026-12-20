# Turns the Online Retail II workbook into one CSV for setup.kql.
# Data: Online Retail II, UCI Machine Learning Repository, CC BY 4.0.
# Usage: python prepare.py online_retail_II.xlsx sales.csv
# Needs: pip install openpyxl
import csv
import sys

from openpyxl import load_workbook

src, dst = sys.argv[1], sys.argv[2]
wb = load_workbook(src, read_only=True)
n = 0
with open(dst, "w", newline="", encoding="utf-8") as f:
    w = csv.writer(f)
    w.writerow(["Invoice", "StockCode", "Description", "Quantity", "InvoiceDate", "Price", "CustomerId", "Country"])
    for ws in wb.worksheets:  # one sheet per year
        rows = ws.iter_rows(values_only=True)
        next(rows)  # the header
        for r in rows:
            invoice, stock, desc, qty, date, price, cust, country = r[:8]
            w.writerow([invoice, stock, desc, qty, date.isoformat() if date else "", price,
                        int(cust) if cust not in (None, "") else "", country])
            n += 1
print(f"{n} rows written to {dst}")
