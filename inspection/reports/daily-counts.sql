-- 每日样本量和事件覆盖
SELECT device AS 设备, SUBSTR(ts,1,INSTR(ts,'T')-1) COLLATE timestamp AS 日期, COUNT(*) AS 样本数,
       COUNT(DISTINCT metric) AS 指标数, COUNT(DISTINCT NULLIF(event,'')) AS 不同具名事件数
FROM samples WHERE :device IS NULL OR device=:device
GROUP BY device, 日期 ORDER BY 日期 DESC, device;
