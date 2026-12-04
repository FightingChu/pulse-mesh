-- 每日告警及当前确认进度
SELECT device AS 设备, SUBSTR(ts,1,INSTR(ts,'T')-1) COLLATE timestamp AS 创建日期, COUNT(*) AS 创建数,
       SUM(level='critical') AS 严重数, SUM(acked) AS 已确认数, SUM(acked=0) AS 待确认数
FROM alerts WHERE :device IS NULL OR device=:device
GROUP BY device, 创建日期 ORDER BY 创建日期 DESC, device;
