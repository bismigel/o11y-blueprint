const express=require('express'); const client=require('prom-client'); const pino=require('pino');
const logger=pino({level:'info'}); const app=express(); client.collectDefaultMetrics({register:client.register});
const httpRequests=new client.Counter({name:'http_requests_total',help:'Total HTTP requests',labelNames:['method','route','status']});
app.get('/healthz',(_req,res)=>res.json({status:'ok'}));
app.get('/checkout',async(req,res)=>{
  httpRequests.inc({method:'GET',route:'/checkout',status:'200'});
  logger.info({msg:'checkout page requested',route:'/checkout'});
  const r=await fetch('http://checkout-api/checkout',{headers:{'accept':'application/json'}});
  res.status(r.status).json(await r.json().catch(()=>({})));
});
app.get('/metrics',async(_req,res)=>{res.set('Content-Type',client.register.contentType);res.end(await client.register.metrics());});
app.listen(3000,()=>logger.info({msg:'web-app listening',port:3000}));
