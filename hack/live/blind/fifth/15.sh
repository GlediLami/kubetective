CMD="changes -n cart"
change() {
  roll cart deployment/cart
  roll cart deployment/prices
  roll cart deployment/recommendations
  sleep 30
  kubectl -n cart set image deployment/prices app=busybox:1.36.0 >/dev/null
  sleep 30
  kubectl -n cart set env deployment/cart REDIS_HOST=cart-redis-new >/dev/null
  sleep 30
  kubectl -n cart scale deployment/cart-worker --replicas=3 >/dev/null
  sleep 30
  kubectl -n cart create quota team --hard=pods=40 >/dev/null
  sleep 30
  kubectl -n cart set env deployment/recommendations MODEL=v7 >/dev/null
}
shown() { kubectl -n cart logs -l app=cart --tail=20 | grep "bad address" >/dev/null; }
