# last quarter = previous fiscal quarter? likely the last completed quarter relative to latest data.
# max date in FY2027 Q2. last quarter means FY2027 Q1: Apr-Jun 2026.
start='2026-04-01'; end='2026-06-30'
qdf=sales[(sales['OrderDate']>=start)&(sales['OrderDate']<=end)]
revenue=(qdf['SalesAmount']-qdf['DiscountAmount']).sum()
gm=(revenue-qdf['TotalCost'].sum())/revenue
revenue, gm
