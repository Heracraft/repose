-- Owned hosts report their private LAN and VPN local SSH edge addresses
-- (ip:port, RFC1918 / CGNAT / IPv6 ULA only, max 8) in Hello and Heartbeat
-- so clients on the same network connect directly without hairpinning through
-- the central edge (DECISIONS I-3041).
alter table hosts
  add column if not exists local_addrs text[] not null default '{}';
