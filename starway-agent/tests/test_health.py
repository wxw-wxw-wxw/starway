"""
应用基础健康检查测试。

该测试不访问真实数据库、Redis 或大模型，
只验证 FastAPI 应用能够被测试客户端正常加载和调用。
"""

async def test_health_check(client):
    """
    访问健康检查接口时，应返回 HTTP 200 和预期服务状态。
    """
    
    response = await client.get("/health")

    assert response.status_code == 200
    assert response.json() == {
        "status":"ok",
        "service":"smart-classroom-agent",
    }