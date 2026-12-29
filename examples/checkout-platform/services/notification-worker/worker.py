"""Python queue consumer: pops receipt jobs from redis-queue and sends receipts."""
import json, redis
queue = redis.Redis(host="redis-queue", port=6379, decode_responses=True)
while True:
    entry = queue.blpop("receipts", timeout=5)
    if entry:
        _, job = entry
        print(json.dumps({"msg": "receipt sent", "service": "notification-worker", **json.loads(job)}))
