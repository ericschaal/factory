#!/bin/sh
# Keeps every container, an agent run or a docker build, off private
# addresses, the docker host and its LAN. Run it as root on the docker host
# at every boot; each rule is checked (-C) before it is inserted, so running
# it again adds nothing twice. br-+ is docker's bridges (br+ would take in a
# host's own br0), docker0 its default one.
iptables -N DOCKER-USER 2>/dev/null || true
for n in 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 169.254.0.0/16 100.64.0.0/10; do
  for i in 'br-+' docker0; do
    iptables -C DOCKER-USER -i "$i" -d "$n" -j REJECT 2>/dev/null || iptables -I DOCKER-USER -i "$i" -d "$n" -j REJECT
  done
done
# The docker host itself, but its DNS: containers on the default bridge
# (docker build) resolve names through it. The ACCEPTs go in after the
# REJECT, at the top, so they come first.
for i in 'br-+' docker0; do
  iptables -C INPUT -i "$i" -j REJECT 2>/dev/null || iptables -I INPUT -i "$i" -j REJECT
  for p in udp tcp; do
    iptables -C INPUT -i "$i" -p "$p" --dport 53 -j ACCEPT 2>/dev/null || iptables -I INPUT -i "$i" -p "$p" --dport 53 -j ACCEPT
  done
done
