sales['OrderDate']=pd.to_datetime(sales['OrderDate'])
df=sales.merge(cust,on='CustomerKey',how='left')
df['FY']=np.where(df['OrderDate'].dt.month>=4, df['OrderDate'].dt.year+1, df['OrderDate'].dt.year)
uk2026=df[(df['Country']=='United Kingdom') & (df['FY']==2026)]
uk2026['CustomerKey'].nunique()
