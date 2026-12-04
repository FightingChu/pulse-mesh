-- 每日分指标极值
SELECT device AS 设备, metric AS 指标, SUBSTR(ts,1,INSTR(ts,'T')-1) COLLATE timestamp AS 日期,
       MIN(value) AS 最小值, MAX(value) AS 最大值, COUNT(*) AS 样本数
FROM samples WHERE :device IS NULL OR device=:device
GROUP BY device, metric, 日期 ORDER BY 日期 DESC, device, metric;
