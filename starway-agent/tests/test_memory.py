"""
长期记忆接口回归测试。

当前覆盖：
1. 登录用户可以新增长期记忆；
2. 用户只能查询自己的长期记忆；
3. 用户不能删除其他人的长期记忆；
4. 正常删除后，重复删除同一条记忆应失败；
5. 未登录用户不能访问长期记忆接口。
"""

MEMORY_LIST_URL = "/ai/memory"
MEMORY_CREATE_URL = "/ai/memory/pin"

async def create_memory(
    client,
    headers: dict[str, str],
    content: str,
):
    """
    调用长期记忆新增接口。

    这是测试辅助函数，不以 test_ 开头，
    pytest 不会将其识别成单独测试。
    """
    return await client.post(
        MEMORY_CREATE_URL,
        headers=headers,
        json={
            "content": content,
        },
    )


async def list_memories(
    client,
    headers: dict[str, str],
):
    """
    查询当前登录用户的全部长期记忆。
    """
    return await client.get(
        MEMORY_LIST_URL,
        headers=headers,
    )


async def test_create_and_list_memory(
    client,
    user_a_headers,
):
    """
    用户新增长期记忆后，应能在自己的记忆列表中查到。

    返回数据应包含 id、content 和 created_at，
    供前端展示和删除指定记忆。
    """
    content = "回答数学问题时请多举例子"

    create_response = await create_memory(
        client=client,
        headers=user_a_headers,
        content=content,
    )
    assert create_response.status_code == 200

    list_response = await list_memories(
        client=client,
        headers=user_a_headers,
    )

    assert list_response.status_code == 200

    response_data = list_response.json()

    assert response_data["status"] == "success"
    assert isinstance(response_data["data"], list)
    assert len(response_data["data"]) == 1

    memory = response_data["data"][0]

    assert isinstance(memory["id"], int)
    assert memory["content"] == content
    assert "created_at" in memory

    # 记忆接口不需要向前端重复暴露用户名。
    assert "username" not in memory


async def test_users_can_only_list_their_own_memories(
    client,
    user_a_headers,
    user_b_headers,
):
    """
    用户 A 和用户 B 的长期记忆必须相互隔离。

    用户 A 查询列表时不能看到用户 B 的记忆，
    用户 B 查询列表时也不能看到用户 A 的记忆。
    """
    user_a_content = "用户 A 的长期记忆"
    user_b_content = "用户 B 的长期记忆"

    user_a_create_response = await create_memory(
        client=client,
        headers=user_a_headers,
        content=user_a_content,
    )

    user_b_create_response = await create_memory(
        client=client,
        headers=user_b_headers,
        content=user_b_content,
    )

    assert user_a_create_response.status_code == 200
    assert user_b_create_response.status_code == 200

    user_a_list_response = await list_memories(
        client=client,
        headers=user_a_headers,
    )

    user_b_list_response = await list_memories(
        client=client,
        headers=user_b_headers,
    )

    assert user_a_list_response.status_code == 200
    assert user_b_list_response.status_code == 200

    user_a_memories = user_a_list_response.json()["data"]
    user_b_memories = user_b_list_response.json()["data"]

    assert [memory["content"] for memory in user_a_memories] == [
        user_a_content
    ]

    assert [memory["content"] for memory in user_b_memories] == [
        user_b_content
    ]


async def test_user_cannot_delete_other_users_memory(
    client,
    user_a_headers,
    user_b_headers,
):
    """
    用户 B 即使知道用户 A 的 memory_id，
    也不能删除用户 A 的长期记忆。
    """
    create_response = await create_memory(
        client=client,
        headers=user_a_headers,
        content="用户 A 的受保护记忆",
    )

    assert create_response.status_code == 200

    list_response = await list_memories(
        client=client,
        headers=user_a_headers,
    )

    assert list_response.status_code == 200

    memory_id = list_response.json()["data"][0]["id"]

    unauthorized_delete_response = await client.delete(
        f"{MEMORY_LIST_URL  }/{memory_id}",
        headers=user_b_headers,
    )

    # 对不存在和无权限的数据统一返回 404，
    # 避免向请求者泄露该 memory_id 是否真实存在。
    assert unauthorized_delete_response.status_code == 404

    # 用户 B 删除失败后，用户 A 的记忆必须仍然存在。
    user_a_list_response = await list_memories(
        client=client,
        headers=user_a_headers,
    )

    user_a_memories = user_a_list_response.json()["data"]

    assert len(user_a_memories) == 1
    assert user_a_memories[0]["id"] == memory_id


async def test_delete_memory_and_repeat_delete_returns_404(
    client,
    user_a_headers,
):
    """
    用户第一次删除自己的记忆应成功。

    再次删除相同 memory_id 时，数据库 rowcount 为 0，
    接口应返回 404，而不是错误地显示删除成功。
    """
    create_response = await create_memory(
        client=client,
        headers=user_a_headers,
        content="即将被删除的记忆",
    )

    assert create_response.status_code == 200

    list_response = await list_memories(
        client=client,
        headers=user_a_headers,
    )

    memory_id = list_response.json()["data"][0]["id"]

    first_delete_response = await client.delete(
        f"{MEMORY_LIST_URL}/{memory_id}",
        headers=user_a_headers,
    )

    assert first_delete_response.status_code == 200

    second_delete_response = await client.delete(
        f"{MEMORY_LIST_URL}/{memory_id}",
        headers=user_a_headers,
    )

    assert second_delete_response.status_code == 404

    final_list_response = await list_memories(
        client=client,
        headers=user_a_headers,
    )

    assert final_list_response.status_code == 200
    assert final_list_response.json()["data"] == []


async def test_unauthenticated_user_cannot_access_memories(client):
    """
    未登录用户不能新增、查询或删除长期记忆。
    """
    create_response = await client.post(
        MEMORY_CREATE_URL,
        json={
            "content": "未登录用户的记忆",
        },
    )

    list_response = await client.get(MEMORY_LIST_URL)

    delete_response = await client.delete(
        f"{MEMORY_LIST_URL}/1",
    )

    assert create_response.status_code == 401
    assert list_response.status_code == 401
    assert delete_response.status_code == 401