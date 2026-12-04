-- 温度观测覆盖与范围
SELECT device AS 设备, COUNT(*) AS 样本总数, COUNT(temp) AS 附温度样本数,
       MIN(temp) AS 最低摄氏度, MAX(temp) AS 最高摄氏度,
       MAX(CASE WHEN temp IS NOT NULL THEN ts END COLLATE timestamp) AS 末次有温度记录
FROM samples WHERE :device IS NULL OR device=:device
GROUP BY device ORDER BY device;
