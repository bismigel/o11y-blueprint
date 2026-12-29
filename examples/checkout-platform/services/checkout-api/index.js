const express=require('express'); const {Pool}=require('pg'); const {createClient}=require('redis'); const client=require('prom-client'); const pino=require('pino');
const logger=pino({level:'info'}); const app=express();
const pool=new Pool({host:'pg-main',port:5432,database:'checkout',user:'checkout',password:process.env.PG_PASSWORD||''});
const redis=createClient({url:'redis://redis-queue:6379'}); redis.connect();
client.collectDefaultMetrics({register:client.register});
const checkoutDuration=new client.Histogram({name:'checkout_duration_seconds',help:'Checkout duration',labelNames:['service']});
app.get('/healthz',(_req,res)=>res.json({status:'ok'}));
app.post('/checkout',async(req,res)=>{
  const end=checkoutDuration.startTimer({service:'checkout-api'});
  logger.info({msg:'checkout started',service:'checkout-api'});
  const r=await fetch('http://payments-api/charge',{method:'POST',headers:{'content-type':'application/json','traceparent':req.headers.traceparent||''},body:JSON.stringify(req.body||{})});
  const payment=await r.json().catch(()=>({}));
  await pool.query('INSERT INTO orders (payment_id) VALUES ($1)',[payment.payment_id||'unknown']);
  await redis.rPush('receipts',JSON.stringify({payment_id:payment.payment_id}));
  logger.info({msg:'checkout completed',service:'checkout-api',payment_id:payment.payment_id});
  end(); res.status(r.status).json(payment);
});
app.get('/metrics',async(_req,res)=>{res.set('Content-Type',client.register.contentType);res.end(await client.register.metrics());});
app.listen(3000,()=>logger.info({msg:'checkout-api listening',port:3000}));
