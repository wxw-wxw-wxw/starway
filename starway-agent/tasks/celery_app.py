from celery import Celery
from dotenv import load_dotenv
import os
import time
from core.logger import logger

load_dotenv()
REDIS_URL=os.getenv("REDIS_URL","redis://localhost:6379/0")  
celery_app=Celery("ai_tasks",broker=REDIS_URL,backend=REDIS_URL)

@celery_app.task
def generate_math_paper(username:str):
    """
    当前仅为测试,在Phase5将完善该模块的业务代码
    """
    logger.info(f'开始生成试卷,任务归属:{username}')
    logger.success(f'{username}的试卷生成完毕')
    time.sleep(20)
    print(f'{username}的试卷生成完毕')
    return{
        'status':'success',
        'message':f'{username}的试卷生成完毕',
        'download_link':f'https://mock-ai-teacher.com/papers/{username}_paper.pdf'

    }