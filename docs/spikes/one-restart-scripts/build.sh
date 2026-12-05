#!/bin/sh
W=/home/drew/repo/mads/.claude/worktrees/agent-a384c4c401b979616
cd $W
for v in v9.0.1 v9.0.2; do
  mkdir -p /tmp/spike1/dist/$v/bin /tmp/spike1/dist/$v/ui
  echo "<html></html>" > /tmp/spike1/dist/$v/ui/index.html
  for p in mads:cmd/mads data:services/data router:services/router session:services/session pipeline:services/pipeline mesh:services/mesh update:services/update; do
    n=${p%%:*}; d=${p#*:}
    go build -ldflags "-X github.com/drewkidwell/mads/pkg/buildinfo.version=$v" -o /tmp/spike1/dist/$v/bin/$n ./$d || echo FAIL $n
  done
done
ls /tmp/spike1/dist/v9.0.1/bin
