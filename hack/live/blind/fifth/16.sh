CMD="upgrade-check"
change() { roll basket deployment/basket-api; roll basket deployment/search-ui; }
shown() { [ "$(kubectl -n basket get pdb basket-api search-ui -o jsonpath='{.items[*].status.disruptionsAllowed}')" = "0 1" ]; }
