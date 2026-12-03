-- 各设备故障标签分布
SELECT device AS 设备, fault AS 诊断标签, COUNT(*) AS 次数,
       MIN(ts) AS 首次诊断, MAX(ts) AS 末次诊断
FROM diagnoses WHERE :device IS NULL OR device=:device
GROUP BY device, fault ORDER BY device, 次数 DESC, fault;
