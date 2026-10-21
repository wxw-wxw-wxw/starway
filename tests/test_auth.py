"""
认证接口回归测试。

当前覆盖：
1. 显式注册成功；
2. 重复用户名注册失败；
3. 正确密码登录成功；
4. 错误密码登录失败。

注意：
登录接口使用 OAuth2PasswordRequestForm，
所以请求数据必须使用 form 表单，而不是 JSON。
"""

TEST_USERNAME = "test_student"
TEST_PASSWORD = "TestPassword123"


async def register_test_user(
    client,
    username: str = TEST_USERNAME,
    password: str = TEST_PASSWORD,
):
    """
    调用显式注册接口创建测试用户。

    这是测试辅助函数，不以 test_ 开头，
    因此 pytest 不会把它识别成独立测试用例。
    """
    return await client.post(
        "/auth/register",
        json={
            "username": username,
            "password": password,
        },
    )


async def test_register_success(client):
    """
    使用未注册的用户名时，显式注册应成功。
    """
    response = await register_test_user(client)

    assert response.status_code == 200

    response_data = response.json()

    assert response_data["status"] == "success"
    assert TEST_USERNAME in response_data["message"]

    # 注册接口不应把密码哈希或 Token 返回给客户端。
    assert "hashed_password" not in response_data
    assert "access_token" not in response_data
    assert "refresh_token" not in response_data


async def test_duplicate_register_returns_400(client):
    """
    同一个用户名连续注册两次时，第二次应返回 400。
    """
    first_response = await register_test_user(client)
    second_response = await register_test_user(client)

    assert first_response.status_code == 200
    assert second_response.status_code == 400

    response_data = second_response.json()

    assert response_data["code"] == 400
    assert "已被注册" in response_data["message"]
    assert response_data["data"] is None


async def test_login_with_correct_password(client):
    """
    已注册用户使用正确密码登录时，应获得双 Token。
    """
    register_response = await register_test_user(client)

    assert register_response.status_code == 200

    # OAuth2PasswordRequestForm 接收 application/x-www-form-urlencoded，
    # 因此这里必须使用 data，而不是 json。
    login_response = await client.post(
        "/auth/login",
        data={
            "username": TEST_USERNAME,
            "password": TEST_PASSWORD,
        },
    )

    assert login_response.status_code == 200

    response_data = login_response.json()

    assert response_data["status"] == "success"
    assert response_data["token_type"] == "bearer"
    assert isinstance(response_data["access_token"], str)
    assert isinstance(response_data["refresh_token"], str)
    assert response_data["access_token"]
    assert response_data["refresh_token"]


async def test_login_with_wrong_password_returns_401(client):
    """
    已注册用户使用错误密码登录时，应返回 401，
    且不能签发任何 Token。
    """
    register_response = await register_test_user(client)

    assert register_response.status_code == 200

    login_response = await client.post(
        "/auth/login",
        data={
            "username": TEST_USERNAME,
            "password": "WrongPassword123",
        },
    )

    assert login_response.status_code == 401

    response_data = login_response.json()

    assert response_data["code"] == 401
    assert response_data["message"] == "密码错误"
    assert response_data["data"] is None

    # 登录失败响应中绝不能包含 Token。
    assert "access_token" not in response_data
    assert "refresh_token" not in response_data