const express=require('express'); const {corpLog}=require('@corp/logger');
const app=express();
app.get('/healthz',(_req,res)=>res.json({status:'ok'}));
app.post('/charge',async(req,res)=>{
  corpLog.info({msg:'charge requested',service:'payments-api'});
  const payment={payment_id:'pay_fixture_123',status:'succeeded'};
  corpLog.info({msg:'charge succeeded',service:'payments-api',payment_id:payment.payment_id});
  res.json(payment);
});
app.listen(3000);
