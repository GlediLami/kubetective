CMD="scan -n landing"
change() { roll landing deployment/landing-web; }
shown() { event landing 'deployments.apps "landing" not found'; }
