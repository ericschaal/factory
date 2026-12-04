#!/bin/sh
# Keeps every container, an agent run or a docker build, off private
# addresses, the docker host and its LAN. Run it as root on the docker host
# at every boot; each rule is checked (-C) before it is inserted, so running
# it again adds nothing twice.
iptables -N DOCKER-USER 2>/dev/null || true
for n in 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 169.254.0.0/16 100.64.0.0/10; do
  for i in 'br+' docker0; do
    iptables -C DOCKER-USER -i "$i" -d "$n" -j REJECT 2>/dev/null || iptables -I DOCKER-USER -i "$i" -d "$n" -j REJECT
  done
done
for i in 'br+' docker0; do
  iptables -C INPUT -i "$i" -j REJECT 2>/dev/null || iptables -I INPUT -i "$i" -j REJECT
done
