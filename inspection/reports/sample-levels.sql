-- 同指标等级分布
SELECT device AS 设备, metric AS 指标, COALESCE(NULLIF(level,''),'未提供') AS 等级,
       COUNT(*) AS 样本数, MIN(ts) AS 首次记录, MAX(ts) AS 最近记录
FROM samples WHERE :device IS NULL OR device=:device
GROUP BY device, metric, level ORDER BY device, metric, 样本数 DESC, level;
