"""
=============================================================================
多模态 OCR 提取与流水线中枢 (Vision LLM Pipeline Orchestrator)
职责: 负责读取 PDF 截取的图片，编码后请求阿里云大模型，提取数学文本和 LaTeX 公式，并双写落盘。
=============================================================================
"""
import base64
import os
import dashscope
from dashscope import MultiModalConversation
import json
from http import HTTPStatus
from dotenv import load_dotenv
import time
from pdf_parser import process_math_pdf

dashscope.base_http_api_url = "https://dashscope.aliyuncs.com/api/v1"
load_dotenv()

def encode_image_to_base64(image_path:str)->str:
    """将图片文件转为 Base64 字符串（API 传输标准格式）"""
    if not os.path.exists(image_path):
        raise FileNotFoundError(f'找不到图片:{image_path}')
    
    with open(image_path,'rb') as image_file:
        encoded_string=base64.b64encode(image_file.read()).decode('utf-8')
    
    return encoded_string
system_prompt='请提取图片中的所有文本，保持原有的层级结构，如果是数学公式，请严格使用 LaTeX 格式输出。'

def api_read_base64(base64_string):
    """封装大模型调用请求"""
    messages=[
        {
            'role':'system',
            'content':system_prompt,
    },
    {
        'role':'user',
        'content':[
            {'image':f'data:image/png;base64,{base64_string}'},
            {'text':'按照提示词提取图片中的文本'}
            ]
    }    
    ]
    print('正在发起请求')
    response=MultiModalConversation.call(
        api_key=os.getenv('QWEN_API_KEY'),
        model='qwen3.6-plus',
        messages=messages
    )
    if response.status_code==HTTPStatus.OK:
        content=response.output.choices[0].message.content
        clean_content='\n'.join([item.get('text','')for item in content if 'text' in item])
        return clean_content,response
    else:
        print(f'API调用失败,错误码:{response.code}|原因:{response.message}')
        return None,response

def save_data(content,raw_resp,page_num):
    """
    双写策略 (Dual-Write Pattern) 落盘引擎
    
    设计亮点:
    不仅保存了清洗后的纯正 clean_md，还将大模型返回的原始 JSON (raw_resp) 完整存档。
    这被称为“防重算底座”：未来如果清洗逻辑发生变化，无需再次调用昂贵的大模型 API，
    只需读取历史 JSON 重新洗一遍即可。
    """
    md_path=f'data/clean_md/textbook_page_{page_num}.md'
    json_path=f'data/raw_json/response_page_{page_num}.json'

    
    try:
        with open(md_path,'w',encoding='utf-8') as md_file:
            md_file.write(content)

        with open(json_path,'w',encoding='utf-8') as json_file:
            json.dump(dict(raw_resp),json_file,ensure_ascii=False,indent=4)    

    except Exception as e:
        print(f'运行失败,原因:{str(e)}')

def Auto(pdf_path):
    """
    ETL 自动流水线 (Pipeline Runner)
    """
    for page_num,img_path in process_math_pdf(pdf_path):
        print(f'第{page_num}张照片路径:{img_path}')

        try:
            base64_data=encode_image_to_base64(img_path)
            content,raw_resp=api_read_base64(base64_data)
        
            if content:
                save_data(content,raw_resp,page_num)
                print(f'第{page_num}页成功处理完毕并保存')
            else:
                print(f'第{page_num}页未能获取正常内容')
        except Exception as e:
            print(f'第{page_num}出现问题:{str(e)}')
        finally:
            if os.path.exists(img_path):
                os.remove(img_path)
                print(f'{img_path}已销毁')
        
        time.sleep(3)


if __name__ =="__main__":
    Auto('D:\computer\project2\scripts/7-9_grades\【人教版五四制】七年级下册数学电子课本.pdf')
    