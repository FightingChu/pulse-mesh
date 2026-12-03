-- 已确认告警响应时间
SELECT device AS 设备, id AS 告警编号, level AS 等级, ts AS 创建时间, acked_at AS 确认时间,
       ROUND((JULIANDAY(acked_at)-JULIANDAY(ts))*86400,3) AS 确认耗时秒
FROM alerts WHERE acked=1 AND (:device IS NULL OR device=:device)
ORDER BY 确认耗时秒 DESC, ts DESC, rowid DESC;
