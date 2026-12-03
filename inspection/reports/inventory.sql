-- 设备日志覆盖范围
WITH events(device, ts, source) AS (
    SELECT device, ts, 'sample' FROM samples
    UNION ALL SELECT device, ts, 'diagnosis' FROM diagnoses
    UNION ALL SELECT device, ts, 'alert' FROM alerts
)
SELECT device AS 设备, SUM(source='sample') AS 样本数,
       SUM(source='diagnosis') AS 诊断数, SUM(source='alert') AS 告警数,
       MIN(ts) AS 首条时间, MAX(ts) AS 末条时间
FROM events WHERE :device IS NULL OR device=:device
GROUP BY device ORDER BY device;
