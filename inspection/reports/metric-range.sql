-- 各指标全时段取值范围
SELECT device AS 设备, metric AS 指标, COUNT(*) AS 样本数,
       MIN(value) AS 最小值, MAX(value) AS 最大值, finite_mean(value) AS 平均值
FROM samples WHERE :device IS NULL OR device=:device
GROUP BY device, metric ORDER BY device, metric;
